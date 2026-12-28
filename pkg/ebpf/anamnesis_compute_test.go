// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package ebpf

import (
	"encoding/binary"
	"os"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func monadCommon(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("../../ebpf/monad-common/src/lib.rs")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

type cField struct {
	name         string
	offset, size int
}

// reprC lays out a repr(C) struct of monad-common the way the compiler does.
func reprC(t *testing.T, src, name string) (fields []cField, size int) {
	t.Helper()
	m := regexp.MustCompile(`#\[repr\(C\)\]\n(?:#\[.*\n)*pub struct ` + name + ` \{\n([^}]*)\}`).FindStringSubmatch(src)
	if m == nil {
		t.Fatalf("no repr(C) struct %s in monad-common", name)
	}
	maxAlign := 1
	for _, f := range regexp.MustCompile(`(?m)^\s*pub (\w+): (?:\[(u\d+); (\d+)\]|(u\d+)),`).FindAllStringSubmatch(m[1], -1) {
		n := 1
		if f[3] != "" {
			n, _ = strconv.Atoi(f[3])
		}
		align := map[string]int{"u8": 1, "u16": 2, "u32": 4, "u64": 8}[f[2]+f[4]]
		maxAlign = max(maxAlign, align)
		size = (size + align - 1) / align * align
		fields = append(fields, cField{strings.ToLower(strings.ReplaceAll(f[1], "_", "")), size, n * align})
		size += n * align
	}
	if len(fields) != strings.Count(m[1], "    pub ") {
		t.Fatalf("%s: read %d fields: %+v", name, len(fields), fields)
	}
	return fields, (size + maxAlign - 1) / maxAlign * maxAlign
}

// The Go structs are read field after field, so every byte of padding the
// Rust compiler puts in has to be a field here.
func TestComputeEvents_LayoutMatchesRust(t *testing.T) {
	src := monadCommon(t)
	for name, v := range map[string]any{"ComputeHopEvent": ComputeHopEvent{}, "MemWriteEvent": MemWriteEvent{}} {
		want, size := reprC(t, src, name)
		if got := binary.Size(v); got != size {
			t.Errorf("%s is %d bytes, %d in Rust", name, got, size)
		}
		at := map[string]cField{}
		off := 0
		rt := reflect.TypeOf(v)
		for i := range rt.NumField() {
			f := rt.Field(i)
			n := binary.Size(reflect.Zero(f.Type).Interface())
			at[strings.ToLower(f.Name)] = cField{strings.ToLower(f.Name), off, n}
			off += n
		}
		for _, w := range want {
			if at[w.name] != w {
				t.Errorf("%s: %+v, in Rust %+v", name, at[w.name], w)
			}
		}
	}
}

func TestDecodeComputeHopEvent(t *testing.T) {
	b := make([]byte, ComputeHopEventSize)
	le := binary.LittleEndian
	le.PutUint64(b, 0x0102030405060708)
	b[8], b[9] = EventCacheMiss, 5
	le.PutUint32(b[12:], 0x12345678)
	le.PutUint32(b[16:], 100)
	le.PutUint32(b[20:], 0xABCDEF00)
	want := ComputeHopEvent{TimestampNs: 0x0102030405060708, EventType: EventCacheMiss, HopID: 5, FlowLabel: 0x12345678,
		PC: 100, Instruction: 0xABCDEF00, Flags: 5, CacheHit: 1, MissAddr: 0xDEADBEEF}
	for i := range want.Regs {
		want.Regs[i] = uint32(0x1000 + i)
		le.PutUint32(b[24+4*i:], want.Regs[i])
	}
	b[88], b[89] = 5, 1
	le.PutUint32(b[92:], 0xDEADBEEF)

	got, err := DecodeComputeHopEvent(b)
	if err != nil || *got != want {
		t.Errorf("got %+v, %v\nwant %+v", got, err, want)
	}
	if _, err := DecodeComputeHopEvent(b[:len(b)-1]); err == nil {
		t.Error("a record one byte short was decoded")
	}
}

func TestComputeEventTypesMatchRust(t *testing.T) {
	src := monadCommon(t)
	for name, got := range map[string]uint8{
		"COMPUTE_HOP": EventComputeHop, "CACHE_MISS": EventCacheMiss, "MEM_WRITE": EventMemWrite,
		"MEM_STAGED": EventMemStaged, "SCREEN_WRITE": EventScreenWrite, "KEY_READ": EventKeyRead,
		"COMPUTE_HALT": EventComputeHalt, "COMPUTE_STALL": EventComputeStall,
	} {
		m := regexp.MustCompile(`pub const EVENT_` + name + `: u8 = (0x[0-9a-fA-F]+);`).FindStringSubmatch(src)
		if m == nil {
			t.Errorf("no EVENT_%s in monad-common", name)
			continue
		}
		if want, err := strconv.ParseUint(m[1], 0, 8); err != nil || uint64(got) != want {
			t.Errorf("%s = 0x%02x, 0x%02x in Rust (%v)", name, got, want, err)
		}
	}
}
