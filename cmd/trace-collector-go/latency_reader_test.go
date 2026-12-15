// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package main

import (
	"encoding/binary"
	"strings"
	"testing"
	"time"
)

// ── Helper: create a latency key with known values ──────────────────────────

func makeLatencyKey(pid, tid uint32) *LatencyTraceKey {
	return &LatencyTraceKey{PID: pid, TID: tid}
}

// ── Helper: create a latency entry with known values ────────────────────────

func makeLatencyEntry(rttNS, minRTT, maxRTT, samples, lastUpdate uint64) *LatencyEntry {
	return &LatencyEntry{
		RTTNS:        rttNS,
		MinRTTNS:     minRTT,
		MaxRTTNS:     maxRTT,
		Samples:      samples,
		LastUpdateNS: lastUpdate,
	}
}

// ── LatencyTraceKey encode/decode roundtrip ─────────────────────────────────

func TestLatencyTraceKey_EncodeDecodeRoundtrip(t *testing.T) {
	original := &LatencyTraceKey{PID: 4194303, TID: 4194301}
	original.TraceID[0], original.TraceID[15] = 0xAB, 0xCD

	encoded := original.Encode()
	decoded, err := DecodeLatencyTraceKey(encoded[:])
	if err != nil {
		t.Fatalf("DecodeLatencyTraceKey: %v", err)
	}
	if *decoded != *original {
		t.Errorf("decoded = %+v, want %+v", decoded, original)
	}
}

func TestDecodeLatencyTraceKey_WrongSizeRefused(t *testing.T) {
	for _, n := range []int{0, 10, 23, 25, 40} {
		if _, err := DecodeLatencyTraceKey(make([]byte, n)); err == nil {
			t.Errorf("DecodeLatencyTraceKey accepted %d bytes", n)
		}
	}
}

func TestLatencyTraceKey_String(t *testing.T) {
	if s := makeLatencyKey(7, 8).String(); !strings.Contains(s, "pid=7 tid=8") {
		t.Errorf("String() = %q", s)
	}
}

// ── LatencyEntry encode/decode roundtrip ────────────────────────────────────

func TestLatencyEntry_EncodeDecodeRoundtrip(t *testing.T) {
	original := makeLatencyEntry(5000000, 1000000, 10000000, 42, 9999999)

	encoded := original.Encode()
	decoded, err := DecodeLatencyEntry(encoded[:])
	if err != nil {
		t.Fatalf("DecodeLatencyEntry: %v", err)
	}

	if decoded.RTTNS != original.RTTNS {
		t.Errorf("RTTNS = %d, want %d", decoded.RTTNS, original.RTTNS)
	}
	if decoded.MinRTTNS != original.MinRTTNS {
		t.Errorf("MinRTTNS = %d, want %d", decoded.MinRTTNS, original.MinRTTNS)
	}
	if decoded.MaxRTTNS != original.MaxRTTNS {
		t.Errorf("MaxRTTNS = %d, want %d", decoded.MaxRTTNS, original.MaxRTTNS)
	}
	if decoded.Samples != original.Samples {
		t.Errorf("Samples = %d, want %d", decoded.Samples, original.Samples)
	}
	if decoded.LastUpdateNS != original.LastUpdateNS {
		t.Errorf("LastUpdateNS = %d, want %d", decoded.LastUpdateNS, original.LastUpdateNS)
	}
}

func TestDecodeLatencyEntry_TooShort(t *testing.T) {
	_, err := DecodeLatencyEntry(make([]byte, 10))
	if err == nil {
		t.Error("expected error for short input")
	}
}

// ── RTT calculations ────────────────────────────────────────────────────────

func TestLatencyEntry_RTTDuration(t *testing.T) {
	le := makeLatencyEntry(5_000_000, 0, 0, 1, 0) // 5ms
	if le.RTTDuration() != 5*time.Millisecond {
		t.Errorf("RTTDuration = %v, want 5ms", le.RTTDuration())
	}
}

func TestLatencyEntry_MinRTTDuration(t *testing.T) {
	le := makeLatencyEntry(0, 1_000_000, 0, 1, 0) // 1ms
	if le.MinRTTDuration() != 1*time.Millisecond {
		t.Errorf("MinRTTDuration = %v, want 1ms", le.MinRTTDuration())
	}
}

func TestLatencyEntry_MaxRTTDuration(t *testing.T) {
	le := makeLatencyEntry(0, 0, 50_000_000, 1, 0) // 50ms
	if le.MaxRTTDuration() != 50*time.Millisecond {
		t.Errorf("MaxRTTDuration = %v, want 50ms", le.MaxRTTDuration())
	}
}

func TestLatencyEntry_ZeroRTT(t *testing.T) {
	le := makeLatencyEntry(0, 0, 0, 0, 0)
	if le.RTTDuration() != 0 {
		t.Errorf("RTTDuration = %v, want 0", le.RTTDuration())
	}
}

// ── RTT statistics: min/max/avg ─────────────────────────────────────────────

func TestRTTStatistics_MinMaxAvg(t *testing.T) {
	// Simulate aggregated data: 10 samples, min=1ms, max=10ms, latest=5ms
	le := makeLatencyEntry(
		5_000_000,  // 5ms latest
		1_000_000,  // 1ms min
		10_000_000, // 10ms max
		10,         // 10 samples
		999,
	)

	if le.MinRTTDuration() != 1*time.Millisecond {
		t.Errorf("MinRTT = %v, want 1ms", le.MinRTTDuration())
	}
	if le.MaxRTTDuration() != 10*time.Millisecond {
		t.Errorf("MaxRTT = %v, want 10ms", le.MaxRTTDuration())
	}
	if le.Samples != 10 {
		t.Errorf("Samples = %d, want 10", le.Samples)
	}
}

// ── FormatRTTHuman ──────────────────────────────────────────────────────────

func TestDecodeLatencyEntry_RawBytes(t *testing.T) {
	var b [LatencyEntrySize]byte
	binary.LittleEndian.PutUint64(b[0:8], 5_000_000)    // rtt_ns: 5ms
	binary.LittleEndian.PutUint64(b[8:16], 1_000_000)   // min_rtt_ns: 1ms
	binary.LittleEndian.PutUint64(b[16:24], 10_000_000) // max_rtt_ns: 10ms
	binary.LittleEndian.PutUint64(b[24:32], 100)        // samples
	binary.LittleEndian.PutUint64(b[32:40], 999999)     // last_update_ns

	le, err := DecodeLatencyEntry(b[:])
	if err != nil {
		t.Fatalf("DecodeLatencyEntry: %v", err)
	}

	if le.RTTNS != 5_000_000 {
		t.Errorf("RTTNS = %d, want 5000000", le.RTTNS)
	}
	if le.MinRTTNS != 1_000_000 {
		t.Errorf("MinRTTNS = %d, want 1000000", le.MinRTTNS)
	}
	if le.MaxRTTNS != 10_000_000 {
		t.Errorf("MaxRTTNS = %d, want 10000000", le.MaxRTTNS)
	}
	if le.Samples != 100 {
		t.Errorf("Samples = %d, want 100", le.Samples)
	}
	if le.LastUpdateNS != 999999 {
		t.Errorf("LastUpdateNS = %d, want 999999", le.LastUpdateNS)
	}
}

// ── DecodeLatencyTraceKey raw decode from BPF bytes ─────────────────────────

func TestDecodeLatencyTraceKey_RawBytes(t *testing.T) {
	var b [LatencyTraceKeySize]byte
	b[0], b[15] = 0xAB, 0xCD
	binary.LittleEndian.PutUint32(b[16:20], 4194303)
	binary.LittleEndian.PutUint32(b[20:24], 4194301)

	lk, err := DecodeLatencyTraceKey(b[:])
	if err != nil {
		t.Fatalf("DecodeLatencyTraceKey: %v", err)
	}
	if lk.PID != 4194303 || lk.TID != 4194301 || lk.TraceID[0] != 0xAB || lk.TraceID[15] != 0xCD {
		t.Errorf("key = %+v", lk)
	}
}

// ── Event publishing test ───────────────────────────────────────────────────
