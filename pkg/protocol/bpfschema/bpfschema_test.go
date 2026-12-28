// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package bpfschema

import (
	"bytes"
	"encoding/binary"
	"testing"
	"unsafe"
)

// TestStructSizes verifies that all BPF schema structs have the expected
// wire sizes. rust_source_test.go compares them with the Rust.
func TestStructSizes(t *testing.T) {
	tests := []struct {
		name     string
		size     uintptr
		wantSize uintptr
	}{
		// Q1: HMAC keys.
		{"HMACKeyKey", unsafe.Sizeof(HMACKeyKey{}), 8},
		{"HMACKeyValue", unsafe.Sizeof(HMACKeyValue{}), 40},

		// Q2: Sequence counters.
		{"SeqCounterKey", unsafe.Sizeof(SeqCounterKey{}), 8},
		{"SeqCounterValue", unsafe.Sizeof(SeqCounterValue{}), 16},

		// Q5/Q6 migration tokens and H8 cancel flows use FlowKey and the
		// flow-tracker values in core_maps.go (rust_source_test.go).

		// Q6: Retry tokens.
		{"RetryTokenKey", unsafe.Sizeof(RetryTokenKey{}), 8},
		{"RetryTokenValue", unsafe.Sizeof(RetryTokenValue{}), 48},

		// H2: Error counters.
		{"ErrorCounterKey", unsafe.Sizeof(ErrorCounterKey{}), 8}, // u64 key in shield-ebpf
		{"ErrorCounterValue", unsafe.Sizeof(ErrorCounterValue{}), 8},

		// H4/H12: Settings.
		{"SettingsKey", unsafe.Sizeof(SettingsKey{}), 8},
		{"SettingsValue", unsafe.Sizeof(SettingsValue{}), 16},

		// H5: DoS state.
		{"DoSStateKey", unsafe.Sizeof(DoSStateKey{}), 8},
		{"DoSStateValue", unsafe.Sizeof(DoSStateValue{}), 16},

		// H6: Flow types.
		{"FlowTypeEntry", unsafe.Sizeof(FlowTypeEntry{}), 4},

		// H10: Hop validators.
		{"HopValidatorKey", unsafe.Sizeof(HopValidatorKey{}), 8},
		// HopValidatorValue: 1+1+1+1+16+1+3+4+4 = 32 bytes, hop-ebpf's HopValidator.
		{"HopValidatorValue", unsafe.Sizeof(HopValidatorValue{}), 32},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.size != tt.wantSize {
				t.Errorf("%s size = %d bytes, want %d bytes", tt.name, tt.size, tt.wantSize)
			}
		})
	}
}

// TestRetryTokenKeyBytes pins RetryTokenKey to hop-ebpf's make_retry_key:
// flow_id | src_low48 << 16 as a little-endian u64, src_low48 being the last
// six source address bytes read big-endian. The Rust parser sees only the
// map's u64, so the size check cannot catch a change of byte order.
func TestRetryTokenKeyBytes(t *testing.T) {
	tests := []struct {
		name string
		key  RetryTokenKey
		want uint64
	}{
		{"fd00::1", RetryTokenKey{FlowID: 0xABCD, SrcLow48: [6]byte{0x01}}, 0x0000_0000_0001_ABCD},
		{"::a0b:c0d:e0f", RetryTokenKey{FlowID: 0x0102, SrcLow48: [6]byte{0x0F, 0x0E, 0x0D, 0x0C, 0x0B, 0x0A}}, 0x0A0B_0C0D_0E0F_0102},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			if err := binary.Write(&buf, binary.LittleEndian, tt.key); err != nil {
				t.Fatal(err)
			}
			if got := binary.LittleEndian.Uint64(buf.Bytes()); got != tt.want {
				t.Errorf("key = %#016x, want %#016x", got, tt.want)
			}
		})
	}
}
