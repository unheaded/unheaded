// SPDX-License-Identifier: GPL-3.0-or-later
//! The zhend binary: what it was told to keep survives a stop, and it does not
//! run with a listener missing.

use std::process::{Child, Command, Stdio};
use std::time::Duration;
use zhend::proto::zhen::v1::{zhen_client::ZhenClient, IngestRequest};
use zhend::pu::{FragmentId, TieredStore};

/// Killed when a test ends early.
struct Daemon(Child);

impl Drop for Daemon {
    fn drop(&mut self) {
        let _ = self.0.kill();
        let _ = self.0.wait();
    }
}

fn free_tcp() -> u16 {
    let l = std::net::TcpListener::bind("127.0.0.1:0").unwrap();
    l.local_addr().unwrap().port()
}

fn start(dir: &std::path::Path, grpc: u16, extra: &[&str]) -> Daemon {
    Daemon(
        Command::new(env!("CARGO_BIN_EXE_zhend"))
            .arg("--data-dir")
            .arg(dir)
            .args(["--grpc-addr", &format!("127.0.0.1:{grpc}")])
            .args(["--gossip-addr", "127.0.0.1:0"])
            .args(extra)
            .stdout(Stdio::null())
            .spawn()
            .unwrap(),
    )
}

async fn exit_code(d: &mut Daemon) -> Option<i32> {
    for _ in 0..200 {
        if let Some(s) = d.0.try_wait().unwrap() {
            return s.code();
        }
        tokio::time::sleep(Duration::from_millis(50)).await;
    }
    panic!("zhend still runs after 10 s");
}

#[tokio::test]
async fn sigterm_keeps_what_was_ingested() {
    let tmp = tempfile::TempDir::new().unwrap();
    let port = free_tcp();
    let mut daemon = start(tmp.path(), port, &[]);

    let mut client = None;
    for _ in 0..100 {
        match ZhenClient::connect(format!("http://127.0.0.1:{port}")).await {
            Ok(c) => {
                client = Some(c);
                break;
            }
            Err(_) => tokio::time::sleep(Duration::from_millis(50)).await,
        }
    }
    let mut client = client.expect("zhend did not listen");
    let novel = client
        .ingest(IngestRequest {
            payload: b"kept".to_vec(),
            embedding: vec![],
            content_type: String::new(),
        })
        .await
        .unwrap()
        .into_inner()
        .novel;
    assert!(novel);

    let pid = daemon.0.id().to_string();
    assert!(Command::new("kill")
        .args(["-TERM", &pid])
        .status()
        .unwrap()
        .success());
    assert_eq!(exit_code(&mut daemon).await, Some(0));

    let store = TieredStore::open(tmp.path()).unwrap();
    assert!(store.contains(&FragmentId::from_payload(b"kept")).unwrap());
}

#[tokio::test]
async fn a_port_in_use_ends_the_daemon() {
    let tmp = tempfile::TempDir::new().unwrap();
    let taken = std::net::TcpListener::bind("127.0.0.1:0").unwrap();
    let mut daemon = start(tmp.path(), taken.local_addr().unwrap().port(), &[]);
    assert_eq!(exit_code(&mut daemon).await, Some(1));
}

#[tokio::test]
async fn a_seed_that_is_no_address_ends_the_daemon() {
    let tmp = tempfile::TempDir::new().unwrap();
    let mut daemon = start(
        tmp.path(),
        free_tcp(),
        &["--seed-peer", "peer.example:7302"],
    );
    assert_eq!(exit_code(&mut daemon).await, Some(1));
}
