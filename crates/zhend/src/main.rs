// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.
//! # zhend — Zhen Layer 0 Daemon
//!
//! The anti-fragile knowledge substrate for the Unheaded Protocol.
//!
//! ```text
//! 真 — Truth. The Uncarved Block. The Library that cannot burn.
//! ```
//!
//! Usage:
//!   zhend                     # Start with default config
//!   zhend --data-dir /var/lib/zhend
//!   zhend --grpc-addr [::1]:7300
//!   zhend --seed-peer [::1]:7302
//!
//! GPL-3.0-or-later

use clap::Parser;
use std::sync::Arc;
use tokio::sync::mpsc;
use zhend::de::embedder::Embedder;
use zhend::pu::TieredStore;
use zhend::qi::GossipEngine;
use zhend::ZhenConfig;

/// Zhen Layer 0 — Anti-fragile knowledge substrate.
#[derive(Parser, Debug)]
#[command(name = "zhend")]
#[command(about = "真 — The Library that cannot burn.")]
#[command(version)]
struct Cli {
    /// Data directory for all storage tiers.
    #[arg(long, default_value = "/var/lib/zhend")]
    data_dir: String,

    /// gRPC listen address.
    #[arg(long, default_value = "[::1]:7300")]
    grpc_addr: String,

    /// Serve gRPC off loopback. It has no auth or TLS; refused without this.
    #[arg(long)]
    grpc_allow_non_loopback: bool,

    /// Gossip listen address (UDP).
    #[arg(long, default_value = "[::]:7302")]
    gossip_addr: String,

    /// Seed peers for initial gossip join (repeatable).
    #[arg(long = "seed-peer")]
    seed_peers: Vec<String>,

    /// L1 → L2 sedimentation threshold in seconds.
    #[arg(long, default_value = "3600")]
    l1_to_l2_secs: u64,

    /// L2 → L3 sedimentation threshold in seconds.
    #[arg(long, default_value = "604800")]
    l2_to_l3_secs: u64,

    /// Embedding model path (ONNX). Not read: embeddings are BLAKE3 output.
    #[arg(long)]
    embedding_model: Option<String>,

    /// Embedding dimensions.
    #[arg(long, default_value = "384")]
    embedding_dims: usize,

    /// Gossip fanout per cycle.
    #[arg(long, default_value = "3")]
    gossip_fanout: usize,

    /// Gossip cycle interval in milliseconds.
    #[arg(long, default_value = "1000")]
    gossip_interval_ms: u64,

    /// Log format: "json" or "pretty".
    #[arg(long, default_value = "pretty")]
    log_format: String,
}

#[tokio::main]
async fn main() -> anyhow::Result<()> {
    let cli = Cli::parse();

    // Initialize tracing.
    init_tracing(&cli.log_format);

    tracing::info!(
        data_dir = %cli.data_dir,
        grpc_addr = %cli.grpc_addr,
        gossip_addr = %cli.gossip_addr,
        seed_peers = ?cli.seed_peers,
        "真 zhend starting — the library that cannot burn"
    );

    // Build config.
    let config = ZhenConfig {
        data_dir: cli.data_dir.into(),
        grpc_addr: cli.grpc_addr,
        grpc_allow_non_loopback: cli.grpc_allow_non_loopback,
        gossip_addr: cli.gossip_addr,
        seed_peers: cli.seed_peers,
        l1_to_l2_secs: cli.l1_to_l2_secs,
        l2_to_l3_secs: cli.l2_to_l3_secs,
        embedding_model: cli.embedding_model.map(Into::into),
        embedding_dims: cli.embedding_dims,
        gossip_fanout: cli.gossip_fanout,
        gossip_interval_ms: cli.gossip_interval_ms,
    };

    // Before anything opens: a bind this daemon must refuse stops the start.
    zhend::api::grpc::check_bind(&config.grpc_addr, config.grpc_allow_non_loopback)?;

    // Open tiered store.
    let store = Arc::new(TieredStore::open(&config.data_dir)?);
    tracing::info!("pu tiered store opened");

    // Initialize embedder.
    let embedder = Arc::new(Embedder::new(config.embedding_dims));
    if embedder.is_ready() {
        tracing::info!(dims = config.embedding_dims, "de embedder loaded");
    } else {
        tracing::warn!("de embedder not configured — running without De (relevance). fragments will lack embeddings.");
    }

    // Shutdown channels.
    let (gossip_tx, gossip_rx) = mpsc::channel(1);
    let (sediment_tx, mut sediment_rx) = mpsc::channel::<()>(1);

    // Spawn gossip engine (Qi).
    let gossip_store = Arc::clone(&store);
    let gossip_config = config.clone();
    let mut gossip_handle = tokio::spawn(async move {
        let mut engine = GossipEngine::new(gossip_store, gossip_config, gossip_rx, None);
        engine.run().await
    });

    // Spawn sedimentation loop (L1 → L2 migration).
    let sediment_store = Arc::clone(&store);
    let sediment_interval = config.l1_to_l2_secs;
    let sediment_handle = tokio::spawn(async move {
        let interval = tokio::time::Duration::from_secs(
            std::cmp::max(sediment_interval / 10, 60), // check every 1/10th of threshold, min 60s
        );

        loop {
            tokio::select! {
                _ = tokio::time::sleep(interval) => {
                    match sediment_store.sediment(sediment_interval) {
                        Ok(n) if n > 0 => {
                            tracing::info!(migrated = n, "sedimentation cycle: L1 → L2");
                        }
                        Ok(_) => {} // nothing to migrate
                        Err(e) => {
                            tracing::warn!(error = %e, "sedimentation cycle failed");
                        }
                    }
                }
                _ = sediment_rx.recv() => {
                    tracing::info!("sedimentation loop shutting down");
                    break;
                }
            }
        }
    });

    // Spawn deep sedimentation loop (L2 → L3 migration).
    let deep_store = Arc::clone(&store);
    let deep_interval_secs = config.l2_to_l3_secs;
    let (deep_tx, mut deep_rx) = mpsc::channel::<()>(1);
    let deep_handle = tokio::spawn(async move {
        // Check every 1/10th of threshold, minimum 600s (10 min).
        let interval =
            tokio::time::Duration::from_secs(std::cmp::max(deep_interval_secs / 10, 600));

        loop {
            tokio::select! {
                _ = tokio::time::sleep(interval) => {
                    match deep_store.deep_sediment(deep_interval_secs) {
                        Ok(n) if n > 0 => {
                            tracing::info!(migrated = n, "deep sedimentation cycle: L2 → L3");
                        }
                        Ok(_) => {}
                        Err(e) => {
                            tracing::warn!(error = %e, "deep sedimentation cycle failed");
                        }
                    }
                }
                _ = deep_rx.recv() => {
                    tracing::info!("deep sedimentation loop shutting down");
                    break;
                }
            }
        }
    });

    // Spawn gRPC server.
    let grpc_store = Arc::clone(&store);
    let grpc_embedder = Arc::clone(&embedder);
    let grpc_config = config.clone();
    let grpc_addr = config.grpc_addr.clone();
    let (grpc_tx, grpc_rx) = tokio::sync::oneshot::channel::<()>();
    let mut grpc_handle = tokio::spawn(async move {
        let service = zhend::api::grpc::ZhenService::new(grpc_store, grpc_embedder, grpc_config);
        zhend::api::grpc::serve_until(service, &grpc_addr, async {
            let _ = grpc_rx.await;
        })
        .await
    });

    let mut term = tokio::signal::unix::signal(tokio::signal::unix::SignalKind::terminate())?;
    tracing::info!("真 zhend started");

    // A listener that ends on its own ends the daemon: half of it is not a
    // service.
    let (mut gossip_done, mut grpc_done) = (false, false);
    let failure = tokio::select! {
        r = tokio::signal::ctrl_c() => r.err().map(anyhow::Error::from),
        _ = term.recv() => None,
        r = &mut gossip_handle => {
            gossip_done = true;
            Some(ended("gossip engine", r.map(|r| r.map_err(Into::into))))
        }
        r = &mut grpc_handle => {
            grpc_done = true;
            Some(ended("gRPC server", r))
        }
    };
    tracing::info!("shutting down");

    // Everything that writes stops first; then what is in L1 is all there is.
    let _ = grpc_tx.send(());
    let _ = gossip_tx.try_send(());
    let _ = sediment_tx.try_send(());
    let _ = deep_tx.try_send(());
    let stopped = tokio::time::timeout(tokio::time::Duration::from_secs(5), async {
        if !grpc_done {
            let _ = grpc_handle.await;
        }
        if !gossip_done {
            let _ = gossip_handle.await;
        }
        let _ = sediment_handle.await;
        let _ = deep_handle.await;
    })
    .await;
    if stopped.is_err() {
        tracing::warn!("a client or task did not stop in 5 s; snapshot taken with it open");
    }

    let snapshot = store.snapshot();
    if let Some(e) = failure {
        if let Err(e) = snapshot {
            tracing::error!(error = %e, "L1 snapshot FAILED — hot fragments are lost");
        }
        return Err(e);
    }
    snapshot.map_err(|e| anyhow::anyhow!("L1 snapshot failed, hot fragments are lost: {e}"))?;

    tracing::info!("真 zhend shutdown complete");
    Ok(())
}

/// Why a task that should run until the shutdown did not.
fn ended(what: &str, r: Result<anyhow::Result<()>, tokio::task::JoinError>) -> anyhow::Error {
    match r {
        Ok(Ok(())) => anyhow::anyhow!("{what} stopped"),
        Ok(Err(e)) => e.context(format!("{what} failed")),
        Err(e) => anyhow::Error::from(e).context(format!("{what} died")),
    }
}

fn init_tracing(format: &str) {
    use tracing_subscriber::EnvFilter;

    let filter = EnvFilter::try_from_default_env().unwrap_or_else(|_| EnvFilter::new("zhend=info"));

    match format {
        "json" => {
            tracing_subscriber::fmt()
                .with_env_filter(filter)
                .json()
                .init();
        }
        _ => {
            tracing_subscriber::fmt().with_env_filter(filter).init();
        }
    }
}
