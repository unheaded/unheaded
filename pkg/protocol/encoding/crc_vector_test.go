// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package encoding

import "testing"

// The Monad checksum covers 18 octets (Stevie's ruling 2026-11-24; foundation
// -02's appendix carries these vectors). ebpf/monad-common pins the same two.
func TestMonadChecksumVectors(t *testing.T) {
	asc := make([]byte, 18)
	for i := range asc {
		asc[i] = byte(i)
	}
	for name, c := range map[string]struct {
		in   []byte
		want uint16
	}{
		"standard check": {[]byte("123456789"), 0x29B1},
		"18 zero octets": {make([]byte, 18), 0x45AB},
		"00 to 11":       {asc, 0x9EB8},
	} {
		if got := CRC16CCITT(c.in); got != c.want {
			t.Errorf("%s: %04X, want %04X", name, got, c.want)
		}
	}
}
