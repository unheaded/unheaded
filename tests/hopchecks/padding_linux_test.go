// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

//go:build linux

package hopchecks

import (
	"bytes"
	"encoding/binary"
	"testing"

	"github.com/cilium/ebpf"

	"unheaded/pkg/monadpkt"
)

// TestHopScansOverPadding runs the scan of the real object, compiled and
// accepted by the kernel, over RFC 8200's padding and an option it does not
// know (section 4.2): the Monad behind them is found, and one that is only the
// data of a PadN is not.
func TestHopScansOverPadding(t *testing.T) {
	for name, tt := range map[string]struct {
		before []byte // eight bytes, or none
		found  bool
	}{
		"nothing":           {nil, true},
		"eight Pad1":        {make([]byte, 8), true},
		"PadN":              {[]byte{1, 6, 0, 0, 0, 0, 0, 0}, true},
		"PadN without data": {[]byte{1, 0, 1, 0, 1, 0, 1, 0}, true},
		"Pad1 and PadN":     {[]byte{0, 1, 5, 0, 0, 0, 0, 0}, true},
		"unknown option":    {[]byte{0x05, 6, 0, 0, 0, 0, 0, 0}, true},
		"inside a PadN":     {[]byte{1, 6 + 2 + monadpkt.MonadLen, 0, 0, 0, 0, 0, 0}, false},
		"past the header":   {[]byte{1, 255, 0, 0, 0, 0, 0, 0}, false},
	} {
		t.Run(name, func(t *testing.T) {
			l := newLab(t, objPath())
			const (
				option = monadpkt.MonadOff - 2 // type and length come first
				hbhLen = option - 1
				ipLen  = 14 + 4
			)
			f := frame(t, 0, nil)
			in := append(bytes.Clone(f[:option]), tt.before...)
			in = append(in, f[option:]...)
			in[hbhLen] += byte(len(tt.before) / 8)                                                             // #nosec G115 -- 0 or 1
			binary.BigEndian.PutUint16(in[ipLen:], binary.BigEndian.Uint16(in[ipLen:])+uint16(len(tt.before))) // #nosec G115 -- 0 or 8
			out := make([]byte, len(in))
			verdict, err := l.coll.Programs["hop_xdp"].Run(&ebpf.RunOptions{Data: in, DataOut: out})
			if err != nil || verdict != xdpPass {
				t.Fatalf("verdict %d, %v", verdict, err)
			}
			hops := monadpkt.MonadOff + len(tt.before) + offHopCount
			if got := out[hops] != in[hops]; got != tt.found {
				t.Errorf("the Monad was found: %v, want %v", got, tt.found)
			}
		})
	}
}
