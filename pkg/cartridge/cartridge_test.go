// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package cartridge

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// buildImage mirrors upc-cartridge's Image::encode (ADR-108 ABI v0).
func buildImage(stage uint8, maxInsn, entry, loopBound, flags uint16, rom, data []uint32) []byte {
	return resum(buildUnsummed(stage, maxInsn, entry, loopBound, flags, rom, data))
}

// resum writes the sha256 that fits b's header and body, so that a refusal of
// b is for what its header says.
func resum(b []byte) []byte {
	h := sha256.New()
	h.Write(b[:20])
	h.Write(b[HeaderLen:])
	copy(b[20:HeaderLen], h.Sum(nil))
	return b
}

func buildUnsummed(stage uint8, maxInsn, entry, loopBound, flags uint16, rom, data []uint32) []byte {
	b := make([]byte, 0, HeaderLen+4*(len(rom)+len(data)))
	b = append(b, 'M', 'B', 'C', 'C', 0, stage)
	b = binary.LittleEndian.AppendUint16(b, maxInsn)
	b = binary.LittleEndian.AppendUint16(b, uint16(len(rom)))
	b = binary.LittleEndian.AppendUint16(b, uint16(len(data)))
	b = binary.LittleEndian.AppendUint16(b, entry)
	b = binary.LittleEndian.AppendUint16(b, loopBound)
	b = binary.LittleEndian.AppendUint16(b, flags)
	b = binary.LittleEndian.AppendUint16(b, 0)
	b = append(b, make([]byte, sha256.Size)...)
	for _, w := range append(append([]uint32{}, rom...), data...) {
		b = binary.LittleEndian.AppendUint32(b, w)
	}
	return b
}

func TestDecodeImage(t *testing.T) {
	t.Parallel()
	raw := buildImage(StageXDP, 64, 1, 0, FlagFailClosed, []uint32{0x0F100000, 0xFF000000}, []uint32{7})
	img, err := DecodeImage(raw)
	if err != nil {
		t.Fatal(err)
	}
	if img.Stage != StageXDP || img.MaxInsn != 64 || img.Entry != 1 || img.Flags != FlagFailClosed ||
		len(img.ROM) != 2 || img.ROM[1] != 0xFF000000 || len(img.Data) != 1 || img.Data[0] != 7 {
		t.Fatalf("decoded %+v", img)
	}
	if img.SHA256 != [32]byte(raw[20:52]) {
		t.Fatal("sha not carried")
	}
}

func TestDecodeImage_Hostile(t *testing.T) {
	t.Parallel()
	good := buildImage(StageXDP, 64, 0, 0, 0, []uint32{0xFF000000}, nil)
	mut := func(f func(b []byte) []byte) []byte { return f(append([]byte{}, good...)) }
	cases := map[string][]byte{
		"empty":     nil,
		"short":     good[:51],
		"magic":     mut(func(b []byte) []byte { b[0] = 'X'; return b }),
		"version":   mut(func(b []byte) []byte { b[4] = 1; return b }),
		"stage":     mut(func(b []byte) []byte { b[5] = 9; return b }),
		"rom 0":     mut(func(b []byte) []byte { b[8] = 0; return b }),
		"rom 1025":  mut(func(b []byte) []byte { binary.LittleEndian.PutUint16(b[8:], 1025); return b }),
		"data 1025": mut(func(b []byte) []byte { binary.LittleEndian.PutUint16(b[10:], 1025); return b }),
		"trailing":  mut(func(b []byte) []byte { return append(b, 0) }),
		"reserved":  mut(func(b []byte) []byte { b[18] = 1; return b }),
		"flag":      mut(func(b []byte) []byte { b[16] = 2; return b }),
		"entry":     mut(func(b []byte) []byte { b[12] = 1; return b }),
		"sha":       mut(func(b []byte) []byte { b[52] ^= 1; return b }),
	}
	for name, b := range cases {
		if _, err := DecodeImage(b); !errors.Is(err, ErrImage) {
			t.Errorf("%s: err = %v, want ErrImage", name, err)
		}
	}
	for i := range good {
		for bit := 0; bit < 8; bit++ {
			b := append([]byte{}, good...)
			b[i] ^= 1 << bit
			if _, err := DecodeImage(b); err == nil {
				t.Fatalf("flip byte %d bit %d accepted", i, bit)
			}
		}
	}
}

// The sha256 is no secret: whoever makes an image can make it fit. So each
// rule of the header has to refuse by itself, on an image whose sha is right.
func TestDecodeImage_HeaderRulesHoldWithARightSHA(t *testing.T) {
	t.Parallel()
	one := []uint32{0xFF000000}
	put := func(off int, v uint16) []byte {
		b := buildImage(StageXDP, 64, 0, 0, 0, one, nil)
		binary.LittleEndian.PutUint16(b[off:], v)
		return resum(b)
	}
	for name, c := range map[string]struct {
		b    []byte
		want string
	}{
		"version":     {put(4, 1), "version"},
		"stage":       {buildImage(2, 64, 0, 0, 0, one, nil), "stage"},
		"no rom":      {buildImage(StageXDP, 64, 0, 0, 0, nil, one), "rom_words"},
		"rom 1025":    {buildImage(StageXDP, 64, 0, 0, 0, make([]uint32, SlotWords+1), nil), "rom_words"},
		"data 1025":   {buildImage(StageXDP, 64, 0, 0, 0, one, make([]uint32, SlotWords+1)), "data_words"},
		"rom too few": {put(8, 2), "length"},
		"trailing":    {resum(append(buildImage(StageXDP, 64, 0, 0, 0, one, nil), 0)), "length"},
		"reserved":    {put(18, 1), "reserved"},
		"flag":        {buildImage(StageXDP, 64, 0, 0, FlagFailClosed|2, one, nil), "flag"},
		"entry":       {buildImage(StageXDP, 64, 1, 0, 0, one, nil), "entry"},
	} {
		if _, err := DecodeImage(c.b); !errors.Is(err, ErrImage) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want ErrImage naming %q", name, err, c.want)
		}
	}
	full := buildImage(StageTick, 64, SlotWords-1, 0, 0, make([]uint32, SlotWords), make([]uint32, SlotWords))
	if _, err := DecodeImage(full); err != nil {
		t.Errorf("a full slot: %v", err)
	}
}

func FuzzDecodeImage(f *testing.F) {
	f.Add(buildImage(StageTick, 256, 0, 4, 0, []uint32{0, 0xFF000000}, []uint32{1, 2}))
	f.Fuzz(func(t *testing.T, b []byte) { _, _ = DecodeImage(b) })
}

func TestSlotCfgEncoding(t *testing.T) {
	t.Parallel()
	c := SlotCfg{Active: 1, Stage: StageTick, Flags: 1, MaxInsn: 200, ROMWords: 3, DataWords: 4, Entry: 2, LoopBound: 9, Gen: 0xA1B2C3D4}
	b := c.MarshalBinary()
	want := []byte{1, 1, 1, 0, 200, 0, 3, 0, 4, 0, 2, 0, 9, 0, 0, 0, 0xD4, 0xC3, 0xB2, 0xA1}
	if string(b) != string(want) {
		t.Fatalf("got % x\nwant % x", b, want)
	}
	if got, err := UnmarshalSlotCfg(b); err != nil || got != c {
		t.Fatalf("read back %+v %v", got, err)
	}
	if _, err := UnmarshalSlotCfg(b[1:]); err == nil {
		t.Fatal("short config accepted")
	}
}

// fakeMaps records every map write and fails the one named failOn.
type fakeMaps struct {
	log    []string
	failOn string
}

var errFake = errors.New("fake map failure")

func (f *fakeMaps) put(s string) error {
	if s == f.failOn {
		return errFake
	}
	f.log = append(f.log, s)
	return nil
}
func (f *fakeMaps) putROM(slot, i int, w uint32) error {
	return f.put(fmt.Sprintf("rom %d[%d]=%d", slot, i, w))
}
func (f *fakeMaps) putData(slot, i int, w uint32) error {
	return f.put(fmt.Sprintf("data %d[%d]=%d", slot, i, w))
}
func (f *fakeMaps) putSlot(slot int, c SlotCfg) error {
	return f.put(fmt.Sprintf("slot %d %+v", slot, c))
}

func TestWriteSlot_GenLast(t *testing.T) {
	t.Parallel()
	img, err := DecodeImage(buildImage(StageTick, 64, 1, 9, FlagFailClosed, []uint32{11, 12}, []uint32{13}))
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeMaps{}
	if err := writeSlot(f, 2, img, 7); err != nil {
		t.Fatal(err)
	}
	off := fmt.Sprintf("slot 2 %+v", SlotCfg{})
	on := fmt.Sprintf("slot 2 %+v", SlotCfg{Active: 1, Stage: StageTick, Flags: FlagFailClosed, MaxInsn: 64, ROMWords: 2, DataWords: 1, Entry: 1, LoopBound: 9, Gen: 7})
	want := []string{off, "rom 2[0]=11", "rom 2[1]=12", "data 2[0]=13", on}
	if !slices.Equal(f.log, want) {
		t.Fatalf("writes %q\nwant   %q (config with the new gen must be written LAST)", f.log, want)
	}
	// A write that fails stops there: the slot stays off.
	for i, w := range want {
		f := &fakeMaps{failOn: w}
		if err := writeSlot(f, 2, img, 7); !errors.Is(err, errFake) || !slices.Equal(f.log, want[:i]) {
			t.Errorf("failing %q: err = %v, wrote %q", w, err, f.log)
		}
	}
	for _, slot := range []int{-1, Slots} {
		if err := writeSlot(f, slot, img, 1); err == nil {
			t.Errorf("slot %d accepted", slot)
		}
	}
}

func TestFlowKeyEncoding(t *testing.T) {
	t.Parallel()
	k := FlowKey{Sport: 0x1234, Dport: 9, Proto: 17, L3: 4, Slot: 1}
	k.Src[0], k.Dst[3] = 10, 2
	b := k.MarshalBinary()
	if len(b) != FlowKeySize || b[0] != 10 || b[19] != 2 || b[32] != 0x34 || b[33] != 0x12 || b[34] != 9 || b[36] != 17 || b[37] != 4 || b[38] != 1 {
		t.Fatalf("% x", b)
	}
}

func TestDecodeState(t *testing.T) {
	t.Parallel()
	b := make([]byte, CartStateSize)
	binary.LittleEndian.PutUint32(b[0:], 5)        // r0
	binary.LittleEndian.PutUint32(b[64+4*3:], 77)  // mem[3]
	binary.LittleEndian.PutUint16(b[320:], 9)      // pc
	b[322] = 1                                     // flags
	binary.LittleEndian.PutUint32(b[332:], 0xBEEF) // gen
	s, err := DecodeState(b)
	if err != nil || s.Regs[0] != 5 || s.Mem[3] != 77 || s.PC != 9 || s.Flags != 1 || s.Gen != 0xBEEF {
		t.Fatalf("%+v %v", s, err)
	}
	// FNV-1a over regs||pc||flags||mem, the ADR-108 state hash.
	if s.Hash() == (CartState{}).Hash() {
		t.Fatal("hash ignores state")
	}
	// Cross-language vector shared with monad_common::cart's cart_state_hash_vector.
	var v CartState
	for i := range v.Regs {
		v.Regs[i] = uint32(i)
	}
	for i := range v.Mem {
		v.Mem[i] = uint32(3 * i)
	}
	v.PC, v.Flags = 7, 5
	if got := v.Hash(); got != 0x6da0d6f5 {
		t.Fatalf("hash vector %#x, want 0x6da0d6f5", got)
	}
	if _, err := DecodeState(b[:10]); err == nil {
		t.Fatal("short state accepted")
	}
}

func TestDecodeEvent(t *testing.T) {
	t.Parallel()
	b := make([]byte, CartEventSize)
	le := binary.LittleEndian
	le.PutUint64(b[0:], 1<<40)
	b[8], b[8+32], b[8+36] = 10, 0x35, 17 // src[0], sport lo, proto
	le.PutUint32(b[48:], 0x41)
	le.PutUint32(b[52:], 100)
	le.PutUint32(b[56:], 7)
	b[60], b[61] = 2, StageTick
	want := Event{TsNS: 1 << 40, Flow: FlowKey{Src: [16]byte{10}, Sport: 0x35, Proto: 17}, Kind: 0x41, A: 100, B: 7, Slot: 2, Stage: StageTick}
	if got, err := DecodeEvent(b); err != nil || got != want {
		t.Fatalf("got %+v %v, want %+v", got, err, want)
	}
	if _, err := DecodeEvent(b[1:]); err == nil {
		t.Fatal("short event accepted")
	}
}

func TestDecodeScoreJob(t *testing.T) {
	t.Parallel()
	b := make([]byte, ScoreJobSize)
	b[0], b[32], b[36], b[37], b[38] = 10, 0x35, 17, 4, 1 // src[0], sport lo, proto, l3, slot
	for i := 0; i < FeatWords; i++ {
		binary.LittleEndian.PutUint32(b[40+4*i:], uint32(100+i)) // #nosec G115 -- i < 8
	}
	b[72] = 1
	binary.LittleEndian.PutUint32(b[76:], 0xCAFE)
	j, err := DecodeScoreJob(b)
	if err != nil {
		t.Fatal(err)
	}
	if j.Flow.Src[0] != 10 || j.Flow.Sport != 0x35 || j.Flow.Proto != 17 || j.Flow.L3 != 4 || j.Flow.Slot != 1 {
		t.Fatalf("flow %+v", j.Flow)
	}
	if j.Feat[0] != 100 || j.Feat[7] != 107 || j.SrcSlot != 1 || j.EnqNSLo != 0xCAFE {
		t.Fatalf("job %+v", j)
	}
	if _, err := DecodeScoreJob(b[:79]); err == nil {
		t.Fatal("short job accepted")
	}
	if got := j.MarshalBinary(); string(got) != string(b) {
		t.Fatalf("round trip differs:\n%x\n%x", got, b)
	}
	tj := make([]byte, TickJobSize)
	binary.LittleEndian.PutUint32(tj[0:], 1)
	binary.LittleEndian.PutUint32(tj[4:], 2)
	copy(tj[16:], b)
	binary.LittleEndian.PutUint32(tj[16+ScoreJobSize+64:], 99) // state.mem[0]
	k, err := DecodeTickJob(tj)
	if err != nil || k.Active != 1 || k.Slot != 2 || k.Job != j || k.State.Mem[0] != 99 {
		t.Fatalf("%+v %v", k, err)
	}
	if _, err := DecodeTickJob(tj[1:]); err == nil {
		t.Fatal("short tick job accepted")
	}
}
