// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

// latency_reader.go — the layout of LATENCY_MAP, the probe's running numbers
// a thread: min, max, latest and count under a trace id, pid and tid. The
// collector only counts its entries (latency_sweep.go). What a call measured
// comes from the LATENCY_EVENTS ring, which says which operation it was
// (latency_events.go); the map's key does not.
//
// Per RFC 9669: we use "BPF" (not "eBPF") throughout.

package main

import (
	"encoding/binary"
	"fmt"
	"time"

	"unheaded/pkg/metrics/auto"
	"unheaded/pkg/metrics/prom"
	"unheaded/pkg/protocol/bpfschema"
)

// ── LatencyTraceKey ────────────────────────────────────────────────────────

// LatencyTraceKey mirrors the Rust LatencyTraceKey struct from
// latency-probe/src/common.rs. Size: 16 + 4 + 4 = 24 bytes.
type LatencyTraceKey struct {
	TraceID [16]byte // Socket trace id, big-endian high then low; zero when none
	PID     uint32   // Full kernel pid (tgid)
	TID     uint32   // Full kernel tid
}

// LatencyTraceKeySize is the wire size of a LatencyTraceKey.
const LatencyTraceKeySize = bpfschema.LatencyTraceKeySize

// DecodeLatencyTraceKey decodes a key. Anything but exactly 24 bytes is
// refused: the old 40-byte 5-tuple key must fail loudly, not misparse.
func DecodeLatencyTraceKey(b []byte) (*LatencyTraceKey, error) {
	if len(b) != LatencyTraceKeySize {
		return nil, fmt.Errorf("latency key is %d bytes, want %d", len(b), LatencyTraceKeySize)
	}
	lk := &LatencyTraceKey{}
	copy(lk.TraceID[:], b[0:16])
	lk.PID = binary.LittleEndian.Uint32(b[16:20])
	lk.TID = binary.LittleEndian.Uint32(b[20:24])
	return lk, nil
}

// Encode serializes a LatencyTraceKey to a byte slice.
func (lk *LatencyTraceKey) Encode() [LatencyTraceKeySize]byte {
	var b [LatencyTraceKeySize]byte
	copy(b[0:16], lk.TraceID[:])
	binary.LittleEndian.PutUint32(b[16:20], lk.PID)
	binary.LittleEndian.PutUint32(b[20:24], lk.TID)
	return b
}

// String returns a human-readable representation.
func (lk *LatencyTraceKey) String() string {
	return fmt.Sprintf("trace=%x pid=%d tid=%d", lk.TraceID, lk.PID, lk.TID)
}

// traceHalves returns the trace id as the high and low halves the dashboard's
// LatencyEvent carries.
// LatencyEntry mirrors the Rust LatencyEntry struct from latency-probe/src/common.rs.
// It holds aggregated RTT statistics for one thread under one trace id.
// Size: 8 + 8 + 8 + 8 + 8 = 40 bytes.
type LatencyEntry struct {
	RTTNS        uint64 // Most recent RTT sample (nanoseconds)
	MinRTTNS     uint64 // Minimum observed RTT
	MaxRTTNS     uint64 // Maximum observed RTT
	Samples      uint64 // Number of RTT samples
	LastUpdateNS uint64 // ktime_get_ns() of last update
}

// LatencyEntrySize is the expected wire size of a LatencyEntry.
const LatencyEntrySize = 40

// DecodeLatencyEntry decodes a LatencyEntry from a byte slice (little-endian).
func DecodeLatencyEntry(b []byte) (*LatencyEntry, error) {
	if len(b) < LatencyEntrySize {
		return nil, fmt.Errorf("latency entry too short: %d < %d", len(b), LatencyEntrySize)
	}
	return &LatencyEntry{
		RTTNS:        binary.LittleEndian.Uint64(b[0:8]),
		MinRTTNS:     binary.LittleEndian.Uint64(b[8:16]),
		MaxRTTNS:     binary.LittleEndian.Uint64(b[16:24]),
		Samples:      binary.LittleEndian.Uint64(b[24:32]),
		LastUpdateNS: binary.LittleEndian.Uint64(b[32:40]),
	}, nil
}

// Encode serializes a LatencyEntry to a byte slice.
func (le *LatencyEntry) Encode() [LatencyEntrySize]byte {
	var b [LatencyEntrySize]byte
	binary.LittleEndian.PutUint64(b[0:8], le.RTTNS)
	binary.LittleEndian.PutUint64(b[8:16], le.MinRTTNS)
	binary.LittleEndian.PutUint64(b[16:24], le.MaxRTTNS)
	binary.LittleEndian.PutUint64(b[24:32], le.Samples)
	binary.LittleEndian.PutUint64(b[32:40], le.LastUpdateNS)
	return b
}

// RTTDuration returns the most recent RTT as a time.Duration.
func (le *LatencyEntry) RTTDuration() time.Duration {
	return time.Duration(le.RTTNS) * time.Nanosecond // #nosec G115 -- a measured RTT, far below 292 years
}

// MinRTTDuration returns the minimum RTT as a time.Duration.
func (le *LatencyEntry) MinRTTDuration() time.Duration {
	return time.Duration(le.MinRTTNS) * time.Nanosecond // #nosec G115 -- a measured RTT, far below 292 years
}

// MaxRTTDuration returns the maximum RTT as a time.Duration.
func (le *LatencyEntry) MaxRTTDuration() time.Duration {
	return time.Duration(le.MaxRTTNS) * time.Nanosecond // #nosec G115 -- a measured RTT, far below 292 years
}

var latencyReaderErrors = auto.NewCounterVec(prom.CounterOpts{
	Name: "latency_reader_errors_total",
	Help: "Sweeps of LATENCY_MAP that did not finish",
}, []string{"operation"})
