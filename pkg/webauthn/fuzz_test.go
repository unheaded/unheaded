// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package webauthn

import (
	"bytes"
	"encoding/hex"
	"strings"
	"testing"
)

// cborSeeds are the accept and refuse tables' inputs, and a COSE key.
var cborSeeds = []string{
	"00", "17", "1818", "190100", "1a00010000", "1b0000000100000000", "1b7fffffffffffffff",
	"20", "26", "390100", "3b7fffffffffffffff", "43010203", "40", "646e6f6e65", "f4", "f5",
	"a0", "80", "820102", "a201022060", "8181818100",
	"f93c00", "fa3f800000", "c11a514b67b0", "f6", "f7", "f820", "ff", "5f42010243030405ff",
	"9f0102ff", "bf0102ff", "1c", "1805", "1900ff", "1b00000000ffffffff", "1b8000000000000000",
	"a201020103", "a2616101616102", "a1410100", "818181818100", "430102", "62c328", "0000",
	// an ES256 COSE key: {1: 2, 3: -7, -1: 1, -2: x, -3: y}
	"a5010203262001215820" + strings.Repeat("11", 32) + "225820" + strings.Repeat("22", 32),
}

// FuzzCBOR: the reader never panics; whatever it accepts it can write back
// byte for byte (one shortest form, no duplicate keys); and it stays inside
// its item budget.
func FuzzCBOR(f *testing.F) {
	for _, s := range cborSeeds {
		b, err := hex.DecodeString(s)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(b)
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		v, rest, err := DecodeFirst(b)
		if err != nil {
			return
		}
		used := b[:len(b)-len(rest)]
		if enc := encodeCanonical(v); !bytes.Equal(enc, used) {
			t.Fatalf("accepted %x, re-encodes as %x", used, enc)
		}
		if n := countValues(v); n > MaxItems {
			t.Fatalf("%d values, over the cap", n)
		}
		if _, err := Decode(b); (err == nil) != (len(rest) == 0) {
			t.Fatalf("Decode and DecodeFirst disagree on %x: %v", b, err)
		}
	})
}

func countValues(v Value) int {
	n := 1
	for _, e := range v.Array {
		n += countValues(e)
	}
	for _, p := range v.Map {
		n += countValues(p.Key) + countValues(p.Val)
	}
	return n
}
