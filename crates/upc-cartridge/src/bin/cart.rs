// SPDX-License-Identifier: GPL-3.0-or-later
//! `cart` — build, validate and inspect MBC cartridge images (ADR-108).
//!
//! `cart --help` lists the commands and their options.
//!
//! `diff` without `--out` draws random inputs. With `--out` every case gets
//! the input `pkg/cartridge`'s three-engine test sends through BPF (case i:
//! UDP 10.0.0.1:P+i -> 10.0.0.2:53, 80 bytes, first packet of the flow, clock
//! NS + i*2 s) and writes `case-NNNN.cart` plus `manifest.txt`, one line per
//! case: `case-NNNN.cart sport=P now=NS end=E verdict=V hash=H emits=K:A:B,..|-`.
//!
//! `run` input log: one packet per line, `flow now_ns f0 .. f12` (decimal;
//! `flow` is any label, state is kept per label). Output: one
//! `pkt flow=L step=S verdict=V hash=H` line per packet, `emit flow=L kind a b`
//! per EMIT, `queue flow=L f0..f7` per QUEUE, then `final flow=L hash=H` per
//! flow (sorted). `pkg/cartridge` compares BPF runs against this.
//!
//! `replay` re-executes recorded runs; `diff` runs random cartridges through
//! the shared step and the host MBC emulator in lockstep.

use std::io::{Read, Write};
use std::process::ExitCode;

use monad_common::cart::{N_PKT, N_TICK, STAGE_TICK, STAGE_XDP};
use monad_mbc::cmdline::{Args, Command, Fail, Opt, Spec};
use upc_cartridge::{validate, Image, FLAG_FAIL_CLOSED};

const MAX_INPUT: u64 = 1 << 20; // a .cart is at most 52 + 8 KiB; refuse anything absurd

const fn opt(name: &'static str, value: &'static str, help: &'static str) -> Opt {
    Opt { name, value, help }
}

static SPEC: Spec = Spec {
    name: "cart",
    purpose: "Build, validate, inspect and run MBC cartridge images (ADR-108).",
    version: env!("CARGO_PKG_VERSION"),
    commands: &[
        Command {
            name: "build",
            purpose: "assemble a cartridge image",
            operands: &[],
            options: &[
                opt("--stage", "xdp|tick", "the stage it runs in (required)"),
                opt("--asm", "FILE", "MBC assembly source (required)"),
                opt("-o", "FILE", "the image to write (required)"),
                opt("--data", "FILE", "initial DATA words, little-endian"),
                opt("--max-insn", "N", "instruction budget (default: the stage's cap)"),
                opt("--loop-bound", "N", "calls a tick job may take (default 0)"),
                opt("--entry", "N", "first instruction (default 0)"),
                opt("--fail-closed", "", "a fault drops the packet"),
            ],
        },
        Command {
            name: "validate",
            purpose: "check an image as the loader does (\"-\": stdin)",
            operands: &["FILE"],
            options: &[],
        },
        Command {
            name: "info",
            purpose: "check an image and print its header (\"-\": stdin)",
            operands: &["FILE"],
            options: &[],
        },
        Command {
            name: "run",
            purpose: "reference run of an XDP-stage image",
            operands: &["FILE"],
            options: &[opt("--inputs", "LOG", "packets, a line each: flow now_ns f0..f12 (required)")],
        },
        Command {
            name: "tick",
            purpose: "reference run of a tick-stage image",
            operands: &["FILE"],
            options: &[opt("--jobs", "LOG", "jobs, a line each: label f0..f7 (required)")],
        },
        Command {
            name: "replay",
            purpose: "re-execute the recorded runs of a trace and compare them",
            operands: &["FILE", "TRACE"],
            options: &[
                opt("--slot", "0..3", "the slot (default: the one that ran FILE)"),
                opt("--run", "K", "only the K-th run of the slot"),
                opt("--to", "N", "print the state after step N"),
                opt("--watch", "rN|mem[A]", "print each change of a register or word"),
                opt("--steps", "", "print every step"),
            ],
        },
        Command {
            name: "diff",
            purpose: "compare the shared step with the host emulator on random images",
            operands: &[],
            options: &[
                opt("--seed", "N", "random seed (default 0xc3c35eed)"),
                opt("--count", "N", "images, at most 100000 (default 1000)"),
                opt("--out", "DIR", "write the images and manifest.txt there"),
                opt("--sport-base", "PORT", "UDP source port of the first case (default 10000)"),
                opt("--now-base", "NS", "clock of the first case (default 7000000000)"),
            ],
        },
    ],
    details: "Numbers are decimal or 0x.\nExit status: 0 ok, 1 refused or failed, 2 a wrong command line, 3 divergence (replay, diff).",
    examples: &[
        "cart build --stage xdp --asm cartridges/pass.s -o pass.cart",
        "cart validate pass.cart",
        "cart diff --seed 0x17 --count 20000",
    ],
};

fn read_input(path: &str) -> Result<Vec<u8>, String> {
    let mut buf = Vec::new();
    if path == "-" {
        std::io::stdin()
            .take(MAX_INPUT + 1)
            .read_to_end(&mut buf)
            .map_err(|e| format!("stdin: {e}"))?;
    } else {
        let f = std::fs::File::open(path).map_err(|e| format!("{path}: {e}"))?;
        f.take(MAX_INPUT + 1)
            .read_to_end(&mut buf)
            .map_err(|e| format!("{path}: {e}"))?;
    }
    if buf.len() as u64 > MAX_INPUT {
        return Err(format!("{path}: larger than {MAX_INPUT} bytes"));
    }
    Ok(buf)
}

fn hex(b: &[u8]) -> String {
    b.iter().map(|x| format!("{x:02x}")).collect()
}

/// A 16-bit number option.
fn num16(a: &Args, name: &str) -> Result<Option<u16>, Fail> {
    Ok(a.number(name, u16::MAX.into())?.map(|n| n as u16))
}

fn build(a: &Args) -> Result<(), Fail> {
    let stage = match a.need("--stage")? {
        "xdp" => STAGE_XDP,
        "tick" => STAGE_TICK,
        _ => return Err(a.invalid("--stage")),
    };
    let asm = a.need("--asm")?;
    let out = a.need("-o")?;
    let max_insn = num16(a, "--max-insn")?;
    let loop_bound = num16(a, "--loop-bound")?.unwrap_or(0);
    let entry = num16(a, "--entry")?.unwrap_or(0);
    let flags = a.get("--fail-closed").map_or(0, |_| FLAG_FAIL_CLOSED);
    let src = String::from_utf8(read_input(asm)?).map_err(|_| format!("{asm}: not UTF-8"))?;
    let rom = monad_mbc::assembler::assemble(&src).map_err(|e| format!("{asm}: {e}"))?;
    let data = match a.get("--data") {
        None => vec![],
        Some(p) => {
            let b = read_input(p)?;
            if b.len() % 4 != 0 {
                return Err(
                    format!("{p}: {} bytes is not a whole number of words", b.len()).into(),
                );
            }
            b.as_chunks::<4>()
                .0
                .iter()
                .map(|c| u32::from_le_bytes(*c))
                .collect()
        }
    };
    if rom.is_empty() || rom.len() > 1024 || data.len() > 1024 {
        return Err(format!(
            "rom {} words (1..=1024), data {} words (<=1024)",
            rom.len(),
            data.len()
        )
        .into());
    }
    let cap = if stage == STAGE_XDP { N_PKT } else { N_TICK } as u16;
    let img = Image {
        stage,
        max_insn: max_insn.unwrap_or(cap),
        entry,
        loop_bound,
        flags,
        rom,
        data,
    };
    let report = validate(&img).map_err(|e| format!("{asm}: {e}"))?;
    let bytes = img.encode();
    // What the loader will do first; --entry is only checked there.
    Image::decode(&bytes).map_err(|e| format!("{asm}: {e}"))?;
    std::fs::write(out, &bytes).map_err(|e| format!("{out}: {e}"))?;
    println!(
        "{out}: stage={} rom={} data={} max_insn={} back_edges={} syscalls={:?} bytes={} sha256={}",
        if stage == STAGE_XDP { "xdp" } else { "tick" },
        img.rom.len(),
        img.data.len(),
        report.max_insn,
        report.has_back_edges,
        report.syscalls,
        bytes.len(),
        hex(&img.sha256())
    );
    Ok(())
}

fn check(path: &str, print_info: bool) -> Result<(), String> {
    let b = read_input(path)?;
    let img = Image::decode(&b).map_err(|e| format!("{path}: {e}"))?;
    let r = validate(&img).map_err(|e| format!("{path}: {e}"))?;
    let mut o = std::io::stdout().lock();
    let stage = if img.stage == STAGE_XDP {
        "xdp"
    } else {
        "tick"
    };
    if print_info {
        let _ = writeln!(
            o,
            "stage={stage} rom={} data={} entry={} max_insn={} loop_bound={} fail_closed={} sha256={}",
            img.rom.len(),
            img.data.len(),
            img.entry,
            img.max_insn,
            img.loop_bound,
            img.flags & FLAG_FAIL_CLOSED != 0,
            hex(&img.sha256())
        );
    } else {
        let _ = writeln!(
            o,
            "OK stage={stage} max_insn={} back_edges={} syscalls={:?} sha256={}",
            r.max_insn,
            r.has_back_edges,
            r.syscalls,
            hex(&img.sha256())
        );
    }
    Ok(())
}

fn run_log(img_path: &str, log_path: &str) -> Result<(), String> {
    use upc_cartridge::reference::{run_packet, xdp_verdict, PacketInput};
    let img = Image::decode(&read_input(img_path)?).map_err(|e| format!("{img_path}: {e}"))?;
    validate(&img).map_err(|e| format!("{img_path}: {e}"))?;
    if img.stage != STAGE_XDP {
        return Err("run replays XDP-stage cartridges".into());
    }
    let text =
        String::from_utf8(read_input(log_path)?).map_err(|_| format!("{log_path}: not UTF-8"))?;
    let mut states: std::collections::BTreeMap<String, upc_cartridge::CartState> =
        Default::default();
    let mut o = std::io::stdout().lock();
    for (n, line) in text.lines().enumerate() {
        let t: Vec<&str> = line.split_whitespace().collect();
        if t.is_empty() {
            continue;
        }
        if t.len() != 15 {
            return Err(format!(
                "{log_path}:{}: want `flow now f0..f12`, got {} fields",
                n + 1,
                t.len()
            ));
        }
        let num = |s: &str| {
            s.parse::<u64>()
                .map_err(|_| format!("{log_path}:{}: bad number {s:?}", n + 1))
        };
        let mut inp = PacketInput {
            now_ns: num(t[1])?,
            ..PacketInput::default()
        };
        for (i, f) in inp.fields.iter_mut().enumerate() {
            *f = u32::try_from(num(t[2 + i])?)
                .map_err(|_| format!("{log_path}:{}: f{i} is over 32 bits", n + 1))?;
        }
        let st = states
            .entry(t[0].to_string())
            .or_insert_with(upc_cartridge::CartState::zeroed);
        let out = run_packet(&img, st, &inp);
        let step = out.step.unwrap_or(upc_cartridge::Step::Continue);
        for (k, a, b) in &out.emits {
            let _ = writeln!(o, "emit flow={} {k} {a} {b}", t[0]);
        }
        for q in &out.queued {
            let fs: Vec<String> = q.iter().map(|x| x.to_string()).collect();
            let _ = writeln!(o, "queue flow={} {}", t[0], fs.join(" "));
        }
        let _ = writeln!(
            o,
            "pkt flow={} step={step:?} verdict={} hash={:08x}",
            t[0],
            xdp_verdict(&img, step),
            upc_cartridge::state_hash(st)
        );
    }
    for (flow, st) in &states {
        let _ = writeln!(
            o,
            "final flow={flow} hash={:08x}",
            upc_cartridge::state_hash(st)
        );
    }
    Ok(())
}

/// Reference run of tick-stage jobs: one job per line, `label f0 .. f7`.
/// Output per job: `emit job=L kind a b` per EMIT, then
/// `job job=L step=S calls=C hash=H` (H = state hash after the last call).
fn tick_log(img_path: &str, log_path: &str) -> Result<(), String> {
    use upc_cartridge::reference::run_tick_job;
    let img = Image::decode(&read_input(img_path)?).map_err(|e| format!("{img_path}: {e}"))?;
    validate(&img).map_err(|e| format!("{img_path}: {e}"))?;
    if img.stage != STAGE_TICK {
        return Err("tick replays tick-stage cartridges".into());
    }
    let text =
        String::from_utf8(read_input(log_path)?).map_err(|_| format!("{log_path}: not UTF-8"))?;
    let mut o = std::io::stdout().lock();
    for (n, line) in text.lines().enumerate() {
        let t: Vec<&str> = line.split_whitespace().collect();
        if t.is_empty() {
            continue;
        }
        if t.len() != 1 + monad_common::cart::FEAT_WORDS {
            return Err(format!("{log_path}:{}: want `label f0..f7`", n + 1));
        }
        let mut feat = [0u32; monad_common::cart::FEAT_WORDS];
        for (i, f) in feat.iter_mut().enumerate() {
            *f = t[1 + i]
                .parse()
                .map_err(|_| format!("{log_path}:{}: bad number {:?}", n + 1, t[1 + i]))?;
        }
        // One call per N_TICK budget; a job that still yields after 64 calls
        // is reported as such (a tick cartridge's loop_bound bounds it).
        let (st, calls) = run_tick_job(&img, &feat, 0, 64);
        for c in &calls {
            for (k, a, b) in &c.emits {
                let _ = writeln!(o, "emit job={} {k} {a} {b}", t[0]);
            }
        }
        let step = calls
            .last()
            .and_then(|c| c.step)
            .unwrap_or(upc_cartridge::Step::Continue);
        let _ = writeln!(
            o,
            "job job={} step={step:?} calls={} hash={:08x}",
            t[0],
            calls.len(),
            upc_cartridge::state_hash(&st)
        );
    }
    Ok(())
}

/// What `--watch` follows.
enum Watch {
    Reg(usize),
    Mem(usize),
}

/// r0..r15, or mem[ADDR] with ADDR below 0x100 and 4-aligned.
fn parse_watch(s: &str) -> Option<Watch> {
    if let Some(r) = s.strip_prefix('r') {
        return r.parse().ok().filter(|n| *n < 16).map(Watch::Reg);
    }
    let a = s.strip_prefix("mem[")?.strip_suffix(']')?;
    let addr = match a.strip_prefix("0x") {
        Some(h) => usize::from_str_radix(h, 16),
        None => a.parse(),
    }
    .ok()?;
    (addr < 0x100 && addr % 4 == 0).then_some(Watch::Mem(addr / 4))
}

/// Anamnesis replay (S5 Phase 16): re-execute recorded runs of the slot that
/// ran `img_path` and check every state hash.
///
/// Ok(false) is a divergence; no complete run to compare is an error.
fn replay_cmd(a: &Args) -> Result<bool, Fail> {
    use sha2::{Digest, Sha256};
    use upc_cartridge::replay::{disasm, replay, Trace};
    let (img_path, trace_path) = (a.operand(0), a.operand(1));
    let slot = a.number("--slot", 3)?.map(|n| n as u8);
    let only = num16(a, "--run")?.map(usize::from);
    let to = num16(a, "--to")?.map(usize::from);
    let watch = match a.get("--watch") {
        Some(w) => Some(parse_watch(w).ok_or_else(|| a.invalid("--watch"))?),
        None => None,
    };
    let steps = a.get("--steps").is_some();
    let raw = read_input(img_path)?;
    let img = Image::decode(&raw).map_err(|e| format!("{img_path}: {e}"))?;
    validate(&img).map_err(|e| format!("{img_path}: {e}"))?;
    let file_sha: [u8; 32] = Sha256::digest(&raw).into();
    let trace = {
        let f = std::fs::File::open(trace_path).map_err(|e| format!("{trace_path}: {e}"))?;
        let mut b = Vec::new();
        std::io::Read::take(f, upc_cartridge::replay::MAX_TRACE as u64 + 1)
            .read_to_end(&mut b)
            .map_err(|e| format!("{trace_path}: {e}"))?;
        Trace::parse(&b).map_err(|e| format!("{trace_path}: {e}"))?
    };
    let slot =
        match slot {
            Some(s) => s,
            None => trace.slot_sha.iter().position(|s| *s == file_sha).ok_or(
                "this image is not the one any slot ran in the trace (use --slot to force)",
            )? as u8,
        };
    let rec_sha = trace.slot_sha[slot as usize];
    if rec_sha != [0u8; 32] && rec_sha != file_sha {
        eprintln!(
            "cart: warning: slot {slot} recorded image sha256 {} differs from {img_path}",
            hex(&rec_sha)
        );
    }
    let mut o = std::io::stdout().lock();
    let (mut exact, mut diverged, mut incomplete) = (0, 0, 0);
    let runs: Vec<_> = trace.runs.iter().filter(|r| r.head.slot == slot).collect();
    for (k, run) in runs.iter().enumerate() {
        if only.is_some_and(|n| n != k) {
            continue;
        }
        let mut r = replay(&img, run);
        let stage = if run.head.stage == STAGE_XDP {
            "xdp"
        } else {
            "tick"
        };
        let verdict = if run.end.is_none() {
            incomplete += 1;
            "INCOMPLETE (records dropped)".to_string()
        } else {
            match &r.divergence {
                None => {
                    exact += 1;
                    "BIT-EXACT".to_string()
                }
                Some(d) => {
                    diverged += 1;
                    format!(
                        "DIVERGED at step {} ({}): recorded {:#010x}, replayed {:#010x}",
                        d.idx, d.what, d.recorded, d.replayed
                    )
                }
            }
        };
        let _ = writeln!(
            o,
            "run {k} id={:#x} stage={stage} slot={} gen={} steps={} outcome={:?} emits={:?} {verdict}",
            run.head.run_id,
            run.head.slot,
            run.head.gen,
            r.len(),
            r.outcome,
            r.emits
        );
        if steps {
            for (i, s) in r.steps.iter().enumerate() {
                let _ = writeln!(
                    o,
                    "  {i:>4} pc {:>3} {:<28} -> {:?} hash {:08x}",
                    s.pc,
                    disasm(s.insn, s.pc),
                    monad_common::cart::code_step(s.code),
                    s.hash
                );
            }
        }
        if let Some(w) = &watch {
            let mut last = None;
            for i in 0..=r.len() {
                r.goto(i);
                let (name, v) = match w {
                    Watch::Reg(n) => (format!("r{n}"), r.regs()[*n]),
                    Watch::Mem(n) => (format!("mem[{:#04x}]", n * 4), r.mem()[*n]),
                };
                if last != Some(v) {
                    let _ = writeln!(o, "  @{i:<4} {name} = {v:#x} ({v})");
                    last = Some(v);
                }
            }
        }
        if let Some(n) = to {
            r.goto(n);
            let _ = writeln!(o, "{}", r.inspect());
        }
    }
    let _ = writeln!(
        o,
        "replayed {} runs of slot {slot}: {exact} bit-exact, {diverged} diverged, {incomplete} incomplete ({} orphan records)",
        exact + diverged + incomplete,
        trace.orphans
    );
    if exact + diverged == 0 {
        return Err("no complete run to compare".into());
    }
    Ok(diverged == 0)
}

/// `cart diff`: the S5 Phase 17 differential (shared step vs host MBC
/// emulator, lockstep). Returns Ok(false) on any divergence.
fn diff_cmd(a: &Args) -> Result<bool, Fail> {
    use upc_cartridge::diff::{bpf_case_input, gen_input, gen_xdp_cartridge, lockstep, XorShift};
    let seed = a.number("--seed", u64::MAX)?.unwrap_or(0xC3C3_5EED);
    let count = a.number("--count", 100_000)?.unwrap_or(1000) as u32;
    if count == 0 {
        return Err(a.invalid("--count")); // it would compare nothing
    }
    let out = a.get("--out");
    let sport_base = a.number("--sport-base", 65_535)?.unwrap_or(10_000) as u32;
    // Room for the clock of the last case.
    let now_base = a
        .number("--now-base", u64::MAX / 2)?
        .unwrap_or(7_000_000_000);
    if out.is_some() && sport_base + count > 65_536 {
        return Err(Fail::Usage(
            "--sport-base and --count leave the range of UDP ports".into(),
        ));
    }
    if let Some(dir) = &out {
        std::fs::create_dir_all(dir).map_err(|e| format!("{dir}: {e}"))?;
    }
    let mut e = XorShift::new(seed);
    let mut manifest = String::new();
    let (mut steps, mut diverged) = (0usize, 0u32);
    let mut ends = std::collections::BTreeMap::<String, u32>::new();
    let o = &mut std::io::stdout().lock();
    for i in 0..count {
        let img = gen_xdp_cartridge(&mut e);
        let (sport, now) = (sport_base + i, now_base + i as u64 * 2_000_000_000);
        let input = match out {
            Some(_) => bpf_case_input(sport as u16, now),
            None => gen_input(&mut e),
        };
        validate(&img).map_err(|e| format!("case {i}: generator bug, image rejected: {e}"))?;
        let raw = img.encode();
        match lockstep(&img, &input) {
            Ok(a) => {
                steps += a.steps;
                let kind = a.end.to_string();
                let kind = kind.split(':').next().unwrap_or("").to_string();
                *ends.entry(kind).or_default() += 1;
                if let Some(dir) = &out {
                    let name = format!("case-{i:04}.cart");
                    std::fs::write(format!("{dir}/{name}"), &raw)
                        .map_err(|e| format!("{dir}/{name}: {e}"))?;
                    let emits = if a.emits.is_empty() {
                        "-".to_string()
                    } else {
                        a.emits
                            .iter()
                            .map(|(k, x, y)| format!("{k}:{x}:{y}"))
                            .collect::<Vec<_>>()
                            .join(",")
                    };
                    manifest.push_str(&format!(
                        "{name} sport={sport} now={now} end={} verdict={} hash={:08x} emits={emits}\n",
                        a.end,
                        a.end.xdp_verdict(),
                        upc_cartridge::state_hash(&a.state)
                    ));
                }
            }
            Err(d) => {
                diverged += 1;
                let _ = writeln!(o, "case {i}: {d}\n  image {}", hex(&raw));
                if let Some(dir) = &out {
                    let _ = std::fs::write(format!("{dir}/diverged-{i:04}.cart"), &raw);
                }
            }
        }
    }
    if let Some(dir) = &out {
        std::fs::write(format!("{dir}/manifest.txt"), manifest)
            .map_err(|e| format!("{dir}/manifest.txt: {e}"))?;
    }
    let ends: Vec<String> = ends.iter().map(|(k, v)| format!("{k} {v}")).collect();
    let _ = writeln!(
        o,
        "diff: {count} cartridges (seed {seed:#x}), {steps} instructions compared, {diverged} diverged; ends: {}",
        ends.join(", ")
    );
    Ok(diverged == 0)
}

fn main() -> ExitCode {
    SPEC.main(|a| {
        let same = match a.command {
            "replay" => replay_cmd(a)?,
            "diff" => diff_cmd(a)?,
            other => {
                match other {
                    "build" => build(a)?,
                    "validate" => check(a.operand(0), false)?,
                    "info" => check(a.operand(0), true)?,
                    "run" => run_log(a.operand(0), a.need("--inputs")?)?,
                    _ => tick_log(a.operand(0), a.need("--jobs")?)?,
                }
                true
            }
        };
        Ok(if same {
            ExitCode::SUCCESS
        } else {
            ExitCode::from(3)
        })
    })
}
