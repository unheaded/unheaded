// SPDX-License-Identifier: GPL-2.0-only
// Copyright (c) 2026 Stevie Bellis.

//! A unit of Type=notify runs its ExecStartPost, and starts what is ordered
//! after it, only once the loader has said READY=1. The loader says it after
//! the programs are attached and the pins made, so `unheaded hop mode` and a
//! ring reader find their pins. No kernel is needed: a name the loader does
//! not know is skipped, so it reaches the wait with nothing loaded.

use std::os::unix::net::UnixDatagram;
use std::path::{Path, PathBuf};
use std::process::{Child, Command, Stdio};
use std::time::Duration;

const WAIT: Duration = Duration::from_secs(20);

fn scratch(tag: &str) -> PathBuf {
    let dir = std::env::temp_dir().join(format!("ebpf-loader-{tag}-{}", std::process::id()));
    let _ = std::fs::remove_dir_all(&dir);
    std::fs::create_dir_all(&dir).expect("scratch dir");
    std::fs::write(dir.join("no-such-program"), b"object").expect("write object");
    dir
}

fn spawn(dir: &Path, notify: Option<&Path>) -> Child {
    let mut cmd = Command::new(env!("CARGO_BIN_EXE_ebpf-loader"));
    cmd.args(["--only", "no-such-program", "--obj-dir"])
        .arg(dir)
        .arg("--allow-untrusted-ebpf-obj-dir")
        .arg("--pid-file")
        .arg(dir.join("loader.pid"))
        .stdout(Stdio::null())
        .stderr(Stdio::null());
    match notify {
        Some(path) => cmd.env("NOTIFY_SOCKET", path),
        None => cmd.env_remove("NOTIFY_SOCKET"),
    };
    cmd.spawn().expect("run ebpf-loader")
}

fn stop(mut child: Child) {
    let _ = Command::new("kill")
        .args(["-TERM", &child.id().to_string()])
        .status();
    let _ = child.wait();
}

#[test]
fn says_ready_once_everything_is_loaded() {
    let dir = scratch("notify");
    let sock_path = dir.join("notify.sock");
    let sock = UnixDatagram::bind(&sock_path).expect("bind the notify socket");
    sock.set_read_timeout(Some(WAIT)).expect("timeout");

    let child = spawn(&dir, Some(&sock_path));
    let mut buf = [0u8; 64];
    let got = sock.recv(&mut buf);
    // The PID file is written before READY: by then the wait has begun.
    let pid_file_there = dir.join("loader.pid").exists();
    stop(child);

    let n = got.expect("the loader never said it was ready");
    assert_eq!(&buf[..n], b"READY=1", "not sd_notify's ready message");
    assert!(pid_file_there, "READY came before the loader had finished");
    let _ = std::fs::remove_dir_all(&dir);
}

/// A socket that is not there must not stop the loader: readiness is a
/// courtesy to the service manager, the programs are what matters.
#[test]
fn a_dead_notify_socket_does_not_stop_the_loader() {
    let dir = scratch("notify-dead");
    let mut child = spawn(&dir, Some(&dir.join("nobody-listens.sock")));
    let pid_file = dir.join("loader.pid");
    let start = std::time::Instant::now();
    while !pid_file.exists() {
        assert!(
            child.try_wait().expect("wait").is_none(),
            "the loader exited over a notify socket nobody listens on"
        );
        assert!(start.elapsed() < WAIT, "the loader never reached its wait");
        std::thread::sleep(Duration::from_millis(20));
    }
    std::thread::sleep(Duration::from_millis(200));
    assert!(
        child.try_wait().expect("wait").is_none(),
        "the loader exited over a notify socket nobody listens on"
    );
    stop(child);
    let _ = std::fs::remove_dir_all(&dir);
}
