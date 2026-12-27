// SPDX-License-Identifier: GPL-3.0-or-later
//! One gossip engine against a plain UDP socket that plays the peer.

use std::net::SocketAddr;
use std::sync::Arc;
use std::time::Duration;
use tokio::net::UdpSocket;
use tokio::sync::mpsc;
use tokio::time::{timeout, Instant};
use zhend::pu::{codec, Fragment, TieredStore};
use zhend::qi::{GossipEngine, GossipMessage};
use zhend::ZhenConfig;

struct Peer {
    sock: UdpSocket,
    node: SocketAddr,
    store: Arc<TieredStore>,
    _stop: mpsc::Sender<()>,
    _tmp: tempfile::TempDir,
}

/// An engine that has the socket as its only seed.
async fn peer_of(payloads: &[Vec<u8>], interval_ms: u64) -> Peer {
    let sock = UdpSocket::bind("127.0.0.1:0").await.unwrap();
    let probe = UdpSocket::bind("127.0.0.1:0").await.unwrap();
    let node = probe.local_addr().unwrap();
    drop(probe);
    let tmp = tempfile::TempDir::new().unwrap();
    let store = Arc::new(TieredStore::open(tmp.path()).unwrap());
    for p in payloads {
        store
            .ingest(Fragment::new(p.clone(), vec![], None))
            .unwrap();
    }
    let config = ZhenConfig {
        gossip_addr: node.to_string(),
        seed_peers: vec![sock.local_addr().unwrap().to_string()],
        gossip_interval_ms: interval_ms,
        ..ZhenConfig::default()
    };
    let (stop, stopped) = mpsc::channel(1);
    let engine_store = Arc::clone(&store);
    tokio::spawn(async move {
        GossipEngine::new(engine_store, config, stopped, None)
            .run()
            .await
    });
    Peer {
        sock,
        node,
        store,
        _stop: stop,
        _tmp: tmp,
    }
}

impl Peer {
    async fn send(&self, m: &GossipMessage) {
        let _ = self.sock.send_to(&m.encode().unwrap(), self.node).await;
    }

    /// The next message within `wait`; `None` when there is none.
    async fn recv(&self, wait: Duration) -> Option<GossipMessage> {
        let mut buf = vec![0u8; 65_536];
        let (n, _) = timeout(wait, self.sock.recv_from(&mut buf))
            .await
            .ok()?
            .ok()?;
        Some(GossipMessage::decode(&buf[..n]).unwrap())
    }
}

#[tokio::test]
async fn an_empty_node_pings_its_seed() {
    let p = peer_of(&[], 50).await;
    let got = p.recv(Duration::from_secs(5)).await;
    assert!(matches!(got, Some(GossipMessage::Ping { .. })), "{got:?}");
}

// The peer talks more often than the interval, always.
#[tokio::test]
async fn a_talkative_peer_does_not_stop_the_cycle() {
    let p = peer_of(&[b"offered".to_vec()], 300).await;
    let end = Instant::now() + Duration::from_secs(3);
    let mut offers = 0;
    while Instant::now() < end && offers < 3 {
        p.send(&GossipMessage::Ping { incarnation: 1 }).await;
        while let Some(m) = p.recv(Duration::from_millis(20)).await {
            offers += matches!(m, GossipMessage::DigestBatch { .. }) as u32;
        }
    }
    assert!(offers >= 3, "{offers} digest batches in 3 s at 300 ms");
}

#[tokio::test]
async fn a_repeated_want_is_answered_once_and_a_large_fragment_hides_nothing() {
    let small = b"small".to_vec();
    let large = vec![7u8; 80_000];
    let p = peer_of(&[small.clone(), large.clone()], 60_000).await;
    // The first cycle: the engine runs.
    p.recv(Duration::from_secs(5)).await.expect("first cycle");
    let hash = |b: &[u8]| zhend::pu::FragmentId::from_payload(b).0;
    let mut wanted = vec![hash(&large)];
    wanted.extend(std::iter::repeat_n(hash(&small), 100));
    p.send(&GossipMessage::WantBatch { wanted }).await;

    let mut payloads = Vec::new();
    while let Some(m) = p.recv(Duration::from_millis(500)).await {
        if let GossipMessage::FragmentBatch { fragments } = m {
            assert!(!fragments.is_empty(), "an empty batch");
            payloads.extend(fragments.iter().map(|f| codec::decode(f).unwrap().payload));
        }
    }
    assert_eq!(payloads, [small]);
}

#[tokio::test]
async fn a_peer_does_not_set_our_own_records() {
    let p = peer_of(&[], 60_000).await;
    p.recv(Duration::from_secs(5)).await.expect("first cycle");
    let mut f = Fragment::new(b"from the future".to_vec(), vec![], None);
    let id = f.id.clone();
    f.last_accessed += chrono::Duration::days(36_500);
    f.access_count = u64::MAX;
    p.send(&GossipMessage::FragmentBatch {
        fragments: vec![codec::encode(&f).unwrap()],
    })
    .await;
    let mut got = None;
    for _ in 0..100 {
        tokio::time::sleep(Duration::from_millis(20)).await;
        got = p
            .store
            .l1_fragments()
            .unwrap()
            .into_iter()
            .find(|f| f.id == id);
        if got.is_some() {
            break;
        }
    }
    let got = got.expect("not ingested");
    assert_eq!((got.access_count, got.hop_count), (0, 1));
    assert_eq!(
        got.origin_peer,
        Some(p.sock.local_addr().unwrap().to_string())
    );
    assert_eq!(p.store.sediment(0).unwrap(), 1, "never leaves L1");
}
