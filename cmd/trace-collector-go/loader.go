// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

// loader.go — the interface between the collector and its BPF programs. The
// implementation on pkg/ebpf is loader_native.go; the tests have one in
// memory (mock_loader_test.go).
//
// Per RFC 9669: we use "BPF" (not "eBPF") throughout.

package main

import "context"

// ── BPFLoader interface ─────────────────────────────────────────────────────

// BPFLoader abstracts loading and attaching BPF programs.
type BPFLoader interface {
	// Load loads a BPF program from an ELF object file.
	Load(programPath string) error

	// AttachXDP attaches the loaded XDP program to a network interface.
	AttachXDP(iface string) error

	// GetStatsMap returns a reader for flow_tracker's FLOW_STATS counters.
	GetStatsMap() MapReader

	// GetFlowStateMap returns a reader for flow_tracker's FLOWS map (not
	// packet_marker's FLOW_STATE, which nothing reads: ADR-147 decision 19).
	GetFlowStateMap() MapReader

	// GetLatencyMap returns a reader for the LATENCY_MAP.
	GetLatencyMap() MapReader

	// GetPacketEventsCh returns a channel that streams raw packet events
	// from the PACKET_EVENTS ring buffer via mmap, or an error saying why
	// there is none (program not attached, no kernel support). It is the
	// only source of packet traces: there is no poll fallback.
	GetPacketEventsCh(ctx context.Context) (<-chan []byte, error)

	// Close detaches programs and closes all map file descriptors.
	Close() error
}

// MapReader provides access to BPF map contents.
type MapReader interface {
	// Iterate calls fn for each key-value pair in the map.
	// The callback receives copies of the key and value bytes.
	Iterate(fn func(key, value []byte) error) error

	// Lookup reads the value for a given key. Returns nil if not found.
	Lookup(key []byte) ([]byte, error)

	// Delete removes a key from the map.
	Delete(key []byte) error

	// Len returns the current number of entries (if supported).
	Len() int
}
