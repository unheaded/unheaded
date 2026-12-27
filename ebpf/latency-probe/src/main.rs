// SPDX-License-Identifier: GPL-2.0-only
// Copyright (c) 2024-2026 Stevie Bellis.
//! Unheaded Kingdom - Latency Probe Kprobe Program
//!
//! THE WHISPERING VOID measures time itself within the kernel.
//! This kprobe program attaches to TCP functions to measure
//! network latency and RTT at the kernel level.
//!
//! Features:
//! - Measures tcp_sendmsg latency
//! - Tracks tcp_recvmsg timing
//! - Times connects, and accepts that do not block
//! - Associates measurements with trace IDs
//! - Sends latency events to userspace via ring buffer
//! - Aggregates per-thread RTT statistics in LATENCY_MAP (LRU: the least
//!   recently updated thread makes room)

#![no_std]
#![no_main]

mod common;

use aya_ebpf::{
    bindings::BPF_NOEXIST,
    helpers::{bpf_get_current_pid_tgid, bpf_ktime_get_ns, bpf_probe_read_kernel},
    macros::{kprobe, kretprobe, map},
    maps::{HashMap, LruHashMap, RingBuf},
    programs::{ProbeContext, RetProbeContext},
};
use common::{
    LatencyEntry, LatencyTraceKey, LATENCY_STATS_ENTRIES, MAX_LATENCY_MAP_ENTRIES, STAT_MAP_UPDATES,
};
use unheaded_common::{
    accept_is_nonblocking, LatencyEvent, LatencyOperation, TraceId, MAX_LATENCY_ENTRIES,
    RING_BUFFER_SIZE,
};

/// This program's licence, as the kernel asks for it: the helper that reads
/// kernel memory is for GPL programs only, and this file is GPL-2.0-only.
#[unsafe(no_mangle)]
#[unsafe(link_section = "license")]
pub static LICENSE: [u8; 4] = *b"GPL\0";

/// Key for in-flight operation tracking.
#[repr(C)]
#[derive(Clone, Copy, Default)]
struct InflightKey {
    pid_tgid: u64,
    operation: u8,
    _pad: [u8; 7],
}

/// Value for in-flight operation (start time and socket pointer).
#[repr(C)]
#[derive(Clone, Copy, Default)]
struct InflightValue {
    start_ns: u64,
    sock_ptr: u64, // Pointer to socket for correlation
}

/// Map tracking in-flight operations.
/// Key: pid_tgid + operation type
/// Value: start timestamp + socket pointer
/// An LRU hash: a return the kernel did not report (its kretprobe pool is
/// bounded) leaves an entry behind, and a plain hash full of those measured no
/// new thread until the next restart.
#[map]
static INFLIGHT: LruHashMap<InflightKey, InflightValue> =
    LruHashMap::with_max_entries(MAX_LATENCY_ENTRIES, 0);

/// Socket to trace ID mapping.
/// Populated by userspace or other eBPF programs.
#[map]
static SOCK_TRACE: HashMap<u64, TraceId> = HashMap::with_max_entries(MAX_LATENCY_ENTRIES, 0);

/// Ring buffer for latency events to userspace.
#[map]
static LATENCY_EVENTS: RingBuf = RingBuf::with_byte_size(RING_BUFFER_SIZE, 0);

/// Per-thread RTT statistics map.
/// Key: LatencyTraceKey (trace id, pid, tid), Value: LatencyEntry (min/max/latest/samples).
/// An LRU hash: when it is full the kernel evicts the least recently used
/// entry, so a thread that exited makes room and a new thread still gets
/// samples. A plain hash filled up and refused every new key from then on.
/// The Go trace collector's sweep counts its entries.
#[map]
static LATENCY_MAP: LruHashMap<LatencyTraceKey, LatencyEntry> =
    LruHashMap::with_max_entries(MAX_LATENCY_MAP_ENTRIES, 0);

/// Statistics counters.
#[map]
static LATENCY_STATS: HashMap<u32, u64> = HashMap::with_max_entries(LATENCY_STATS_ENTRIES, 0);

// Stats keys
const STAT_SEND_ENTER: u32 = 0;
const STAT_SEND_EXIT: u32 = 1;
const STAT_RECV_ENTER: u32 = 2;
const STAT_RECV_EXIT: u32 = 3;
const STAT_CONNECT_ENTER: u32 = 4;
const STAT_CONNECT_EXIT: u32 = 5;
const STAT_EVENTS_SENT: u32 = 6;
const STAT_EVENTS_DROPPED: u32 = 7;
// Keys 8 (STAT_MAP_UPDATES) and 9 (STAT_MAP_INSERT_FAILED) are in common.rs
// with their host test: the code below relies on 9 being 8 + 1.
const STAT_ACCEPT_ENTER: u32 = 10;
const STAT_ACCEPT_EXIT: u32 = 11;
const STAT_ACCEPT_SKIPPED: u32 = 12;
const STAT_INFLIGHT_FAILED: u32 = 13;

/// Kprobe on tcp_sendmsg entry.
/// Signature: int tcp_sendmsg(struct sock *sk, struct msghdr *msg, size_t size)
#[kprobe]
pub fn tcp_sendmsg_enter(ctx: ProbeContext) -> u32 {
    try_tcp_sendmsg_enter(&ctx).unwrap_or_default()
}

#[inline(always)]
fn try_tcp_sendmsg_enter(ctx: &ProbeContext) -> Result<u32, ()> {
    increment_stat(STAT_SEND_ENTER);

    let pid_tgid = bpf_get_current_pid_tgid();
    let now = unsafe { bpf_ktime_get_ns() };

    // Get socket pointer from first argument
    let sock_ptr: u64 = ctx.arg(0).unwrap_or_default();

    let key = InflightKey {
        pid_tgid,
        operation: LatencyOperation::TcpSend as u8,
        _pad: [0; 7],
    };

    let value = InflightValue {
        start_ns: now,
        sock_ptr,
    };

    start_inflight(&key, &value);

    Ok(0)
}

/// Kretprobe on tcp_sendmsg exit.
#[kretprobe]
pub fn tcp_sendmsg_exit(ctx: RetProbeContext) -> u32 {
    try_tcp_sendmsg_exit(&ctx).unwrap_or_default()
}

#[inline(always)]
fn try_tcp_sendmsg_exit(_ctx: &RetProbeContext) -> Result<u32, ()> {
    increment_stat(STAT_SEND_EXIT);

    let pid_tgid = bpf_get_current_pid_tgid();
    let now = unsafe { bpf_ktime_get_ns() };

    let key = InflightKey {
        pid_tgid,
        operation: LatencyOperation::TcpSend as u8,
        _pad: [0; 7],
    };

    // Look up start time
    let inflight = match unsafe { INFLIGHT.get(&key) } {
        Some(v) => *v,
        None => return Ok(0),
    };

    // Clean up
    let _ = INFLIGHT.remove(&key);

    // Calculate latency
    let latency_ns = now.saturating_sub(inflight.start_ns);

    // Get trace ID from socket mapping
    let trace_id = match unsafe { SOCK_TRACE.get(&inflight.sock_ptr) } {
        Some(tid) => *tid,
        None => TraceId::zero(),
    };

    // Send event
    send_latency_event(pid_tgid, latency_ns, trace_id, LatencyOperation::TcpSend);

    Ok(0)
}

/// Kprobe on tcp_recvmsg entry.
/// Signature varies by kernel version but first arg is usually struct sock *
#[kprobe]
pub fn tcp_recvmsg_enter(ctx: ProbeContext) -> u32 {
    try_tcp_recvmsg_enter(&ctx).unwrap_or_default()
}

#[inline(always)]
fn try_tcp_recvmsg_enter(ctx: &ProbeContext) -> Result<u32, ()> {
    increment_stat(STAT_RECV_ENTER);

    let pid_tgid = bpf_get_current_pid_tgid();
    let now = unsafe { bpf_ktime_get_ns() };

    let sock_ptr: u64 = ctx.arg(0).unwrap_or_default();

    let key = InflightKey {
        pid_tgid,
        operation: LatencyOperation::TcpRecv as u8,
        _pad: [0; 7],
    };

    let value = InflightValue {
        start_ns: now,
        sock_ptr,
    };

    start_inflight(&key, &value);

    Ok(0)
}

/// Kretprobe on tcp_recvmsg exit.
#[kretprobe]
pub fn tcp_recvmsg_exit(ctx: RetProbeContext) -> u32 {
    try_tcp_recvmsg_exit(&ctx).unwrap_or_default()
}

#[inline(always)]
fn try_tcp_recvmsg_exit(_ctx: &RetProbeContext) -> Result<u32, ()> {
    increment_stat(STAT_RECV_EXIT);

    let pid_tgid = bpf_get_current_pid_tgid();
    let now = unsafe { bpf_ktime_get_ns() };

    let key = InflightKey {
        pid_tgid,
        operation: LatencyOperation::TcpRecv as u8,
        _pad: [0; 7],
    };

    let inflight = match unsafe { INFLIGHT.get(&key) } {
        Some(v) => *v,
        None => return Ok(0),
    };

    let _ = INFLIGHT.remove(&key);

    let latency_ns = now.saturating_sub(inflight.start_ns);

    let trace_id = match unsafe { SOCK_TRACE.get(&inflight.sock_ptr) } {
        Some(tid) => *tid,
        None => TraceId::zero(),
    };

    send_latency_event(pid_tgid, latency_ns, trace_id, LatencyOperation::TcpRecv);

    Ok(0)
}

/// Kprobe on tcp_v4_connect entry (for connection establishment latency).
#[kprobe]
pub fn tcp_connect_enter(ctx: ProbeContext) -> u32 {
    try_tcp_connect_enter(&ctx).unwrap_or_default()
}

#[inline(always)]
fn try_tcp_connect_enter(ctx: &ProbeContext) -> Result<u32, ()> {
    increment_stat(STAT_CONNECT_ENTER);

    let pid_tgid = bpf_get_current_pid_tgid();
    let now = unsafe { bpf_ktime_get_ns() };

    let sock_ptr: u64 = ctx.arg(0).unwrap_or_default();

    let key = InflightKey {
        pid_tgid,
        operation: LatencyOperation::TcpConnect as u8,
        _pad: [0; 7],
    };

    let value = InflightValue {
        start_ns: now,
        sock_ptr,
    };

    start_inflight(&key, &value);

    Ok(0)
}

/// Kretprobe on tcp_v4_connect exit.
#[kretprobe]
pub fn tcp_connect_exit(ctx: RetProbeContext) -> u32 {
    try_tcp_connect_exit(&ctx).unwrap_or_default()
}

#[inline(always)]
fn try_tcp_connect_exit(_ctx: &RetProbeContext) -> Result<u32, ()> {
    increment_stat(STAT_CONNECT_EXIT);

    let pid_tgid = bpf_get_current_pid_tgid();
    let now = unsafe { bpf_ktime_get_ns() };

    let key = InflightKey {
        pid_tgid,
        operation: LatencyOperation::TcpConnect as u8,
        _pad: [0; 7],
    };

    let inflight = match unsafe { INFLIGHT.get(&key) } {
        Some(v) => *v,
        None => return Ok(0),
    };

    let _ = INFLIGHT.remove(&key);

    let latency_ns = now.saturating_sub(inflight.start_ns);

    let trace_id = match unsafe { SOCK_TRACE.get(&inflight.sock_ptr) } {
        Some(tid) => *tid,
        None => TraceId::zero(),
    };

    send_latency_event(pid_tgid, latency_ns, trace_id, LatencyOperation::TcpConnect);

    Ok(0)
}

/// Kprobe on inet_csk_accept entry (struct sock *, struct proto_accept_arg *).
///
/// The flags are the first member of proto_accept_arg since Linux 6.10. On an
/// older kernel the second argument is the flags themselves, no address: the
/// read fails and the call is counted as skipped, never measured wrongly.
#[kprobe]
pub fn tcp_accept_enter(ctx: ProbeContext) -> u32 {
    try_tcp_accept_enter(&ctx).unwrap_or_default()
}

#[inline(always)]
fn try_tcp_accept_enter(ctx: &ProbeContext) -> Result<u32, ()> {
    increment_stat(STAT_ACCEPT_ENTER);

    let key = InflightKey {
        pid_tgid: bpf_get_current_pid_tgid(),
        operation: LatencyOperation::TcpAccept as u8,
        _pad: [0; 7],
    };
    let arg: *const i32 = ctx.arg(1).unwrap_or(core::ptr::null());
    let flags = unsafe { bpf_probe_read_kernel(arg) }.unwrap_or(0);
    if !accept_is_nonblocking(flags) {
        // A start left by a call whose return was missed must not be taken
        // for this one's.
        let _ = INFLIGHT.remove(&key);
        increment_stat(STAT_ACCEPT_SKIPPED);
        return Ok(0);
    }

    let value = InflightValue {
        start_ns: unsafe { bpf_ktime_get_ns() },
        sock_ptr: ctx.arg(0).unwrap_or_default(),
    };
    start_inflight(&key, &value);

    Ok(0)
}

/// Kretprobe on inet_csk_accept exit. A null return took no connection
/// (nobody waited, or an error): it is no accept and no latency.
#[kretprobe]
pub fn tcp_accept_exit(ctx: RetProbeContext) -> u32 {
    try_tcp_accept_exit(&ctx).unwrap_or_default()
}

#[inline(always)]
fn try_tcp_accept_exit(ctx: &RetProbeContext) -> Result<u32, ()> {
    increment_stat(STAT_ACCEPT_EXIT);

    let pid_tgid = bpf_get_current_pid_tgid();
    let now = unsafe { bpf_ktime_get_ns() };

    let key = InflightKey {
        pid_tgid,
        operation: LatencyOperation::TcpAccept as u8,
        _pad: [0; 7],
    };
    let inflight = match unsafe { INFLIGHT.get(&key) } {
        Some(v) => *v,
        None => return Ok(0),
    };
    let _ = INFLIGHT.remove(&key);

    if ctx.ret::<u64>().unwrap_or_default() == 0 {
        increment_stat(STAT_ACCEPT_SKIPPED);
        return Ok(0);
    }

    let trace_id = match unsafe { SOCK_TRACE.get(&inflight.sock_ptr) } {
        Some(tid) => *tid,
        None => TraceId::zero(),
    };

    send_latency_event(
        pid_tgid,
        now.saturating_sub(inflight.start_ns),
        trace_id,
        LatencyOperation::TcpAccept,
    );

    Ok(0)
}

/// Note when a call began; count it when the kernel does not take the note.
#[inline(always)]
fn start_inflight(key: &InflightKey, value: &InflightValue) {
    if INFLIGHT.insert(key, value, 0).is_err() {
        increment_stat(STAT_INFLIGHT_FAILED);
    }
}

/// Send latency event to userspace and update the thread's LATENCY_MAP entry.
#[inline(always)]
fn send_latency_event(
    pid_tgid: u64,
    latency_ns: u64,
    trace_id: TraceId,
    operation: LatencyOperation,
) {
    let now = unsafe { bpf_ktime_get_ns() };
    let pid = (pid_tgid >> 32) as u32;
    let tid = pid_tgid as u32;

    let event = LatencyEvent {
        timestamp_ns: now,
        trace_id,
        pid,
        tid,
        latency_ns,
        operation,
        _pad: [0; 7],
    };

    if let Some(mut buf) = LATENCY_EVENTS.reserve::<LatencyEvent>(0) {
        unsafe {
            core::ptr::write(buf.as_mut_ptr(), event);
            buf.submit(0);
        }
        increment_stat(STAT_EVENTS_SENT);
    } else {
        increment_stat(STAT_EVENTS_DROPPED);
    }

    // Update per-thread RTT statistics in LATENCY_MAP.
    let map_key = LatencyTraceKey {
        trace_id: trace_id.to_bytes(),
        pid,
        tid,
    };

    // Read the existing entry or start a new one. STAT_MAP_UPDATES counts the
    // inserts the kernel took; a refused one is counted on the next key
    // (STAT_MAP_INSERT_FAILED), so a map that stops taking samples shows. The
    // key is computed, not branched on: a branch here doubles the paths the
    // verifier walks through increment_stat.
    let failed = match unsafe { LATENCY_MAP.get(&map_key) } {
        Some(existing) => {
            let min_rtt = if latency_ns < existing.min_rtt_ns {
                latency_ns
            } else {
                existing.min_rtt_ns
            };
            let max_rtt = if latency_ns > existing.max_rtt_ns {
                latency_ns
            } else {
                existing.max_rtt_ns
            };
            let updated = LatencyEntry {
                rtt_ns: latency_ns,
                min_rtt_ns: min_rtt,
                max_rtt_ns: max_rtt,
                samples: existing.samples.saturating_add(1),
                last_update_ns: now,
            };
            LATENCY_MAP.insert(&map_key, &updated, 0).is_err()
        }
        None => {
            let new_entry = LatencyEntry {
                rtt_ns: latency_ns,
                min_rtt_ns: latency_ns,
                max_rtt_ns: latency_ns,
                samples: 1,
                last_update_ns: now,
            };
            LATENCY_MAP.insert(&map_key, &new_entry, 0).is_err()
        }
    } as u32;
    increment_stat(STAT_MAP_UPDATES + failed);
}

/// Increment a statistics counter.
#[inline(always)]
fn increment_stat(key: u32) {
    if LATENCY_STATS.get_ptr_mut(&key).is_none() {
        // Refused when another CPU made it first: its count is not reset.
        let _ = LATENCY_STATS.insert(&key, &0u64, BPF_NOEXIST as u64);
    }
    if let Some(val) = LATENCY_STATS.get_ptr_mut(&key) {
        // SAFETY: a map value, checked for NULL; u64 values are 8-byte aligned.
        unsafe { unheaded_common::atomic_add(val, 1) };
    }
}

#[panic_handler]
fn panic(_info: &core::panic::PanicInfo) -> ! {
    loop {}
}
