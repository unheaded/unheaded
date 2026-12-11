// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package webauthn

import (
	"encoding/binary"
	"runtime"
)

// runtimeMem reads the bytes the process has allocated so far.
type runtimeMem struct{ bytes uint64 }

func (m *runtimeMem) read() {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	m.bytes = ms.TotalAlloc
}

// encodeCanonical writes v in the shortest form, map pairs in their order:
// what Decode accepts re-encodes to the same bytes.
func encodeCanonical(v Value) []byte {
	var out []byte
	head := func(major byte, n uint64) {
		switch {
		case n < 24:
			out = append(out, major<<5|byte(n))
		case n <= 0xff:
			out = append(out, major<<5|24, byte(n))
		case n <= 0xffff:
			out = append(out, major<<5|25)
			out = binary.BigEndian.AppendUint16(out, uint16(n))
		case n <= 0xffffffff:
			out = append(out, major<<5|26)
			out = binary.BigEndian.AppendUint32(out, uint32(n))
		default:
			out = append(out, major<<5|27)
			out = binary.BigEndian.AppendUint64(out, n)
		}
	}
	var enc func(v Value)
	enc = func(v Value) {
		switch v.Kind {
		case KindInt:
			if v.Int >= 0 {
				head(0, uint64(v.Int))
			} else {
				head(1, uint64(-1-v.Int))
			}
		case KindBytes:
			head(2, uint64(len(v.Bytes)))
			out = append(out, v.Bytes...)
		case KindText:
			head(3, uint64(len(v.Text)))
			out = append(out, v.Text...)
		case KindArray:
			head(4, uint64(len(v.Array)))
			for _, e := range v.Array {
				enc(e)
			}
		case KindMap:
			head(5, uint64(len(v.Map)))
			for _, p := range v.Map {
				enc(p.Key)
				enc(p.Val)
			}
		case KindBool:
			if v.Bool {
				out = append(out, 0xf5)
			} else {
				out = append(out, 0xf4)
			}
		}
	}
	enc(v)
	return out
}
