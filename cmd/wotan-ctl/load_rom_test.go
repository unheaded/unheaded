// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"unheaded/pkg/logger"
)

// TestDefaultCpuState tests the default CPU state initialization.
func TestDefaultCpuState(t *testing.T) {
	cpu := defaultCpuState(0x123456)

	if cpu.PC != 0 {
		t.Errorf("PC = %d, want 0", cpu.PC)
	}

	if cpu.Regs[15] != 0xFFFF_0000 {
		t.Errorf("Regs[15] = 0x%08X, want 0xFFFF0000", cpu.Regs[15])
	}

	if cpu.Flags != 0 {
		t.Errorf("Flags = %d, want 0", cpu.Flags)
	}
}

// TestEncodeValue tests the encodeValue helper function.
func TestEncodeValue(t *testing.T) {
	tests := []struct {
		name string
		val  interface{}
		want []byte
	}{
		{
			name: "uint32",
			val:  uint32(0x12345678),
			want: []byte{0x78, 0x56, 0x34, 0x12}, // little-endian
		},
		{
			name: "uint64",
			val:  uint64(0x0102030405060708),
			want: []byte{0x08, 0x07, 0x06, 0x05, 0x04, 0x03, 0x02, 0x01}, // little-endian
		},
		{
			name: "int32",
			val:  int32(-1),
			want: []byte{0xFF, 0xFF, 0xFF, 0xFF}, // -1 as signed int32
		},
		{
			name: "byte slice",
			val:  []byte{0x01, 0x02, 0x03},
			want: []byte{0x01, 0x02, 0x03},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := encodeValue(tt.val)
			if err != nil {
				t.Fatalf("encodeValue: %v", err)
			}

			if !bytes.Equal(got, tt.want) {
				t.Errorf("encodeValue(%v) = %v, want %v", tt.val, got, tt.want)
			}
		})
	}
}

// TestEncodeValueErrors tests error cases for encodeValue.
func TestEncodeValueErrors(t *testing.T) {
	_, err := encodeValue(struct{}{})
	if err == nil {
		t.Errorf("encodeValue(struct{}) should return error, got nil")
	}
}

// BenchmarkDisassembleMBC benchmarks the disassembler.
func BenchmarkDisassembleMBC(b *testing.B) {
	insn := uint32(0x01_1_2_0005)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		disassembleMBC(insn)
	}
}

func TestDisassembleMBC(t *testing.T) {
	for insn, want := range map[uint32]string{
		0x01_12_0005: "ADD      r1, r2, 5",
		0x01_12_FFFF: "ADD      r1, r2, -1",
		0x0F_50_0100: "MOVI     r5, 256",
		0x0F_50_FFFE: "MOVI     r5, -2",
		0x0E_37_0000: "MOV      r3, r7",
		0x20_00_0042: "JMP      0x0042",
		0x27_00_FFFF: "CALL     0xFFFF",
		0x28_00_0000: "RET",
		0x29_40_0000: "JMPR     r4",
		0x2A_40_0000: "CALLR    r4",
		0x40_00_0001: "SYSCALL  DRAW_FRAME",
		0x40_00_0010: "SYSCALL  0x0010",
		0x77_12_0003: "UNKNOWN(0x77) r1, r2, 3",
	} {
		if got := disassembleMBC(insn); got != want {
			t.Errorf("%#08x: %q, want %q", insn, got, want)
		}
	}
}

func testContext() *Context { return &Context{Logger: logger.New(io.Discard)} }

// A dry run says what it would do, with no map; a file that is missing or not
// whole words is refused before that.
func TestLoadRomDryRun(t *testing.T) {
	dir := t.TempDir()
	put := func(name string, data []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	rom := put("rom.mbc", []byte{0, 0, 0x10, 0x0F, 5, 0, 0x12, 0x01, 0, 0, 0, 0x28}) // little-endian words
	ctx := testContext()

	out, err := os.Create(filepath.Join(dir, "out"))
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = out
	err = loadRom(ctx, 0x123456, rom, filepath.Join(dir, "no-maps"), true, true, true)
	os.Stdout = stdout
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(out.Name())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"[DRY-RUN] Would load 3 instructions", "[DRY-RUN] Would initialize CPU state for flow label 0x123456",
		"Size: 12 bytes", "000000: MOVI     r1, 0\n", "000001: ADD      r1, r2, 5\n", "000002: RET\n",
	} {
		if !strings.Contains(string(got), want) {
			t.Errorf("no %q in\n%s", want, got)
		}
	}

	for _, bad := range []string{put("odd.mbc", make([]byte, 6)), filepath.Join(dir, "gone.mbc")} {
		if err := loadRom(ctx, 1, bad, filepath.Join(dir, "no-maps"), true, false, false); err == nil {
			t.Errorf("%s: loaded", bad)
		}
	}
}
