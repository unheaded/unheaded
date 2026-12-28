// SPDX-License-Identifier: GPL-3.0-or-later
//! The command line of a tool with subcommands, as `pkg/cmdline` gives it to
//! the Go programs (ADR-111): `--help` on stdout, `--version` on one line, and
//! for a mistake one line on stderr, the `Try` line and exit 2.

use std::collections::HashMap;
use std::io::Write;
use std::process::ExitCode;

/// What a tool is and takes.
pub struct Spec {
    pub name: &'static str,
    pub purpose: &'static str,
    pub version: &'static str,
    pub commands: &'static [Command],
    /// Printed after the commands: exit status, file formats.
    pub details: &'static str,
    pub examples: &'static [&'static str],
}

pub struct Command {
    pub name: &'static str,
    pub purpose: &'static str,
    /// The operands, each one required.
    pub operands: &'static [&'static str],
    pub options: &'static [Opt],
}

/// An option; `value` is the name of its value, or "" for a switch.
pub struct Opt {
    pub name: &'static str,
    pub value: &'static str,
    pub help: &'static str,
}

/// Why a command ended without its result.
#[derive(Debug)]
pub enum Fail {
    /// The command line is wrong: exit 2.
    Usage(String),
    /// The work was refused or failed: exit 1.
    Work(String),
}

impl From<String> for Fail {
    fn from(e: String) -> Fail {
        Fail::Work(e)
    }
}

impl From<&str> for Fail {
    fn from(e: &str) -> Fail {
        Fail::Work(e.into())
    }
}

/// The arguments of one command.
#[derive(Debug)]
pub struct Args {
    pub command: &'static str,
    operands: Vec<String>,
    options: HashMap<&'static str, String>,
}

impl Args {
    /// The operand at `i`, which `parse` has seen to be there.
    pub fn operand(&self, i: usize) -> &str {
        &self.operands[i]
    }

    /// The value of an option, `Some("")` for a switch that is set.
    pub fn get(&self, name: &str) -> Option<&str> {
        self.options.get(name).map(String::as_str)
    }

    pub fn need(&self, name: &str) -> Result<&str, Fail> {
        self.get(name)
            .ok_or_else(|| Fail::Usage(format!("option '{name}' is required")))
    }

    /// A number of at most `max`, decimal or 0x.
    pub fn number(&self, name: &str, max: u64) -> Result<Option<u64>, Fail> {
        let Some(s) = self.get(name) else {
            return Ok(None);
        };
        match s.strip_prefix("0x") {
            Some(h) => u64::from_str_radix(h, 16),
            None => s.parse(),
        }
        .ok()
        .filter(|n| *n <= max)
        .map(Some)
        .ok_or_else(|| self.invalid(name))
    }

    /// The mistake of a value the option does not take.
    pub fn invalid(&self, name: &str) -> Fail {
        let got = self.get(name).unwrap_or("");
        Fail::Usage(format!("invalid argument '{got}' for '{name}'"))
    }
}

impl Spec {
    /// Runs `work` with the process's arguments and returns its exit status.
    pub fn main(&self, work: impl FnOnce(&Args) -> Result<ExitCode, Fail>) -> ExitCode {
        let mut args = Vec::new();
        for a in std::env::args_os().skip(1) {
            match a.into_string() {
                Ok(a) => args.push(a),
                Err(a) => return self.mistake(&format!("argument {a:?} is not UTF-8")),
            }
        }
        // What asks for help asks for nothing else, wherever it stands.
        let asked = |long, short| {
            args.iter()
                .take_while(|a| *a != "--")
                .any(|a| a == long || a == short)
        };
        if asked("--help", "-h") {
            // A reader that has seen enough (`| head`) is no error.
            let _ = std::io::stdout().write_all(self.help().as_bytes());
            return ExitCode::SUCCESS;
        }
        if asked("--version", "-V") {
            let _ = writeln!(
                std::io::stdout(),
                "{} (unheaded) {}",
                self.name,
                self.version
            );
            return ExitCode::SUCCESS;
        }
        match self.parse(args).and_then(|a| work(&a)) {
            Ok(code) => code,
            Err(Fail::Usage(e)) => self.mistake(&e),
            Err(Fail::Work(e)) => {
                eprintln!("{}: {e}", self.name);
                ExitCode::from(1)
            }
        }
    }

    fn mistake(&self, e: &str) -> ExitCode {
        eprintln!(
            "{0}: {e}\nTry '{0} --help' for more information.",
            self.name
        );
        ExitCode::from(2)
    }

    pub fn parse(&self, args: Vec<String>) -> Result<Args, Fail> {
        let usage = |e: String| Err(Fail::Usage(e));
        let mut args = args.into_iter();
        let cmd = match args.next() {
            None => return usage("missing command".into()),
            Some(a) => match self.commands.iter().find(|c| c.name == a) {
                Some(c) => c,
                None if a.starts_with('-') => return usage(format!("unrecognized option '{a}'")),
                None => return usage(format!("unknown command '{a}'")),
            },
        };
        let mut out = Args {
            command: cmd.name,
            operands: vec![],
            options: HashMap::new(),
        };
        let mut only_operands = false;
        while let Some(a) = args.next() {
            if a == "--" && !only_operands {
                only_operands = true;
            } else if only_operands || a == "-" || !a.starts_with('-') {
                if out.operands.len() == cmd.operands.len() {
                    return usage(format!("extra operand '{a}'"));
                }
                out.operands.push(a);
            } else {
                let (name, given) = match a.split_once('=') {
                    Some((n, v)) => (n, Some(v.to_string())),
                    None => (a.as_str(), None),
                };
                let Some(opt) = cmd.options.iter().find(|o| o.name == name) else {
                    return usage(format!("unrecognized option '{name}'"));
                };
                let value = match (opt.value, given) {
                    ("", None) => String::new(),
                    ("", Some(_)) => {
                        return usage(format!("option '{name}' doesn't allow an argument"))
                    }
                    (_, Some(v)) => v,
                    (_, None) => match args.next() {
                        Some(v) => v,
                        None => return usage(format!("option '{name}' requires an argument")),
                    },
                };
                out.options.insert(opt.name, value);
            }
        }
        if let Some(missing) = cmd.operands.get(out.operands.len()) {
            return usage(format!("missing operand {missing}"));
        }
        Ok(out)
    }

    pub fn help(&self) -> String {
        let mut o = format!(
            "Usage: {} COMMAND [OPTION]... [OPERAND]...\n{}\n\nCommands:\n",
            self.name, self.purpose
        );
        for c in self.commands {
            let operands: String = c.operands.iter().map(|x| format!(" {x}")).collect();
            o += &format!("  {}{operands}\n      {}\n", c.name, c.purpose);
            for opt in c.options {
                let head = format!("{} {}", opt.name, opt.value);
                o += &format!("        {:<20} {}\n", head.trim_end(), opt.help);
            }
        }
        o += "\nOptions:\n  -h, --help     display this help and exit\n  -V, --version  output version information and exit\n";
        o += &format!("\n{}\n\nExamples:\n", self.details);
        for e in self.examples {
            o += &format!("  {e}\n");
        }
        o
    }
}
