// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.

package upc

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// flatHeader is a UPCF file whose header claims the given sizes.
func flatHeader(text, data, bss uint32, payload int) []byte {
	bin := CreateUPCFlat(make([]uint32, payload), nil, bss, 0)
	binary.LittleEndian.PutUint32(bin[12:], text)
	binary.LittleEndian.PutUint32(bin[20:], data)
	return bin
}

// Sizes whose sum wraps in 32 bits are refused, not allocated.
func TestParseUPCFlatSizesThatWrap(t *testing.T) {
	// A text of 2^32-8 words and data of 8 "need" nothing.
	if _, _, _, err := ParseUPCFlat(flatHeader(0xFFFFFFF8, 8, 0, 4)); err == nil {
		t.Fatal("accepted")
	}
}

func TestLoadUPCFlatAddressesThatWrap(t *testing.T) {
	ram := make([]uint32, 64)
	if _, err := LoadUPCFlat(flatHeader(0, 4, 0, 4), nil, ram, 0xFFFFFFFE); err == nil {
		t.Error("data that wraps past the end of memory accepted")
	}
	if _, err := LoadUPCFlat(flatHeader(0, 4, 0xFFFFFFFE, 4), nil, ram, 8); err == nil {
		t.Error("BSS that wraps past the end of memory accepted")
	}
}

func TestPrepareBootMemoryRefusesOverlap(t *testing.T) {
	cfg := DefaultBootConfig()
	cfg.BootArgs = strings.Repeat("a", 512)
	mem, err := PrepareBootMemory(cfg)
	if err != nil {
		t.Fatalf("512 bytes of boot args: %v", err)
	}
	if mem[DefaultHandlerAddrWord] != HLTOpcode {
		t.Error("the handler was overwritten")
	}
	cfg.BootArgs += "a"
	if _, err := PrepareBootMemory(cfg); err == nil {
		t.Error("boot args over the default interrupt handler accepted")
	}

	img := filepath.Join(t.TempDir(), "img")
	if err := os.WriteFile(img, make([]byte, 64), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg = DefaultBootConfig()
	cfg.KernelPath, cfg.RamdiskPath = img, img
	cfg.RamdiskAddr = cfg.KernelLoadAddr + 64
	if _, err := PrepareBootMemory(cfg); err != nil {
		t.Errorf("ramdisk right after the kernel: %v", err)
	}
	cfg.RamdiskAddr -= 4
	if _, err := PrepareBootMemory(cfg); err == nil {
		t.Error("a ramdisk over the kernel accepted")
	}
}
