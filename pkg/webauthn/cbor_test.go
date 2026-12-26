// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package webauthn

import (
	"bytes"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"
)

func h(t testing.TB, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(strings.ReplaceAll(s, " ", ""))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestCBORAccepts(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want Value
	}{
		{"zero", "00", Value{Kind: KindInt, Int: 0}},
		{"23", "17", Value{Kind: KindInt, Int: 23}},
		{"24", "1818", Value{Kind: KindInt, Int: 24}},
		{"256", "190100", Value{Kind: KindInt, Int: 256}},
		{"65536", "1a00010000", Value{Kind: KindInt, Int: 65536}},
		{"2^32", "1b0000000100000000", Value{Kind: KindInt, Int: 1 << 32}},
		{"max int64", "1b7fffffffffffffff", Value{Kind: KindInt, Int: 1<<63 - 1}},
		{"-1", "20", Value{Kind: KindInt, Int: -1}},
		{"-7 (ES256)", "26", Value{Kind: KindInt, Int: -7}},
		{"-257", "390100", Value{Kind: KindInt, Int: -257}},
		{"min int64", "3b7fffffffffffffff", Value{Kind: KindInt, Int: -1 << 63}},
		{"bytes", "43010203", Value{Kind: KindBytes, Bytes: []byte{1, 2, 3}}},
		{"empty bytes", "40", Value{Kind: KindBytes, Bytes: []byte{}}},
		{"text", "646e6f6e65", Value{Kind: KindText, Text: "none"}},
		{"false", "f4", Value{Kind: KindBool, Bool: false}},
		{"true", "f5", Value{Kind: KindBool, Bool: true}},
		{"empty map", "a0", Value{Kind: KindMap, Map: []Pair{}}},
		{"empty array", "80", Value{Kind: KindArray, Array: []Value{}}},
		{"array", "820102", Value{Kind: KindArray, Array: []Value{{Kind: KindInt, Int: 1}, {Kind: KindInt, Int: 2}}}},
		{"map int and text keys", "a201022060", Value{Kind: KindMap, Map: []Pair{
			{Key: Value{Kind: KindInt, Int: 1}, Val: Value{Kind: KindInt, Int: 2}},
			{Key: Value{Kind: KindInt, Int: -1}, Val: Value{Kind: KindText, Text: ""}},
		}}},
		{"nesting of 4", "81818181" + "00", Value{Kind: KindArray, Array: []Value{{Kind: KindArray, Array: []Value{{Kind: KindArray, Array: []Value{{Kind: KindArray, Array: []Value{{Kind: KindInt}}}}}}}}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := Decode(h(t, c.in))
			if err != nil {
				t.Fatalf("Decode(%s) = %v", c.in, err)
			}
			if !got.Equal(c.want) {
				t.Fatalf("Decode(%s) = %+v, want %+v", c.in, got, c.want)
			}
			if enc := encodeCanonical(got); !bytes.Equal(enc, h(t, c.in)) {
				t.Fatalf("re-encoded %x, want %s", enc, c.in)
			}
		})
	}
}

func TestCBORRefuses(t *testing.T) {
	long := "59" + "1001" + strings.Repeat("00", 0x1001) // a 4097-byte string: over the input cap
	cases := []struct {
		name string
		in   string
		want error
	}{
		{"empty", "", ErrTruncated},
		{"float16", "f93c00", ErrUnsupported},
		{"float32", "fa3f800000", ErrUnsupported},
		{"float64", "fb3ff0000000000000", ErrUnsupported},
		{"tag", "c11a514b67b0", ErrUnsupported},
		{"null", "f6", ErrUnsupported},
		{"undefined", "f7", ErrUnsupported},
		{"simple value", "f820", ErrUnsupported},
		{"simple value below 24", "f0", ErrUnsupported},
		{"break", "ff", ErrUnsupported},
		{"indefinite bytes", "5f42010243030405ff", ErrUnsupported},
		{"indefinite text", "7f6161ff", ErrUnsupported},
		{"indefinite array", "9f0102ff", ErrUnsupported},
		{"indefinite map", "bf0102ff", ErrUnsupported},
		{"reserved additional info", "1c", ErrMalformed},
		{"not shortest: 1 byte for 5", "1805", ErrNotShortest},
		{"not shortest: 2 bytes for 255", "1900ff", ErrNotShortest},
		{"not shortest: 4 bytes for 65535", "1a0000ffff", ErrNotShortest},
		{"not shortest: 8 bytes for 2^32-1", "1b00000000ffffffff", ErrNotShortest},
		{"not shortest length", "5801" + "00", ErrNotShortest},
		{"uint past int64", "1b8000000000000000", ErrIntRange},
		{"nint past int64", "3b8000000000000000", ErrIntRange},
		{"duplicate int key", "a2010201 03", ErrDuplicateKey},
		{"duplicate text key", "a261610161610 2", ErrDuplicateKey},
		{"bytes as a key", "a1410100", ErrKeyType},
		{"array as a key", "a1800000", ErrKeyType},
		{"bool as a key", "a1f500", ErrKeyType},
		{"nesting of 5", "8181818181" + "00", ErrDepth},
		{"too long", long, ErrTooLong},
		{"length past the input", "43 0102", ErrTruncated},
		{"array count past the input", "83 0102", ErrTruncated},
		{"map count past the input", "a2 0102", ErrTruncated},
		{"argument past the input", "1a 0001", ErrTruncated},
		{"invalid utf-8", "62c328", ErrUTF8},
		{"trailing bytes", "0000", ErrTrailing},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := Decode(h(t, c.in))
			if !errors.Is(err, c.want) {
				t.Fatalf("Decode(%s) = %v, want %v", c.in, err, c.want)
			}
		})
	}
}

func TestCBORDecodeFirstRest(t *testing.T) {
	v, rest, err := DecodeFirst(h(t, "a10102 deadbeef"))
	if err != nil || v.Kind != KindMap || !bytes.Equal(rest, h(t, "deadbeef")) {
		t.Fatalf("%+v %x %v", v, rest, err)
	}
	if got, ok := v.Get(1); !ok || got.Int != 2 {
		t.Fatalf("Get(1) = %+v %v", got, ok)
	}
	if _, ok := v.Get(2); ok {
		t.Fatal("Get(2) found a key that is not there")
	}
	if _, ok := v.GetText("fmt"); ok {
		t.Fatal("GetText found a key that is not there")
	}
}

// The total number of items is bounded, so a hostile input cannot make the
// decoder allocate far past its size.
func TestCBORItemBudget(t *testing.T) {
	in := append(h(t, "99 0101"), bytes.Repeat([]byte{0}, MaxItems)...) // an array of MaxItems+1 items
	if _, err := Decode(in); !errors.Is(err, ErrTooMany) {
		t.Fatalf("Decode = %v, want ErrTooMany", err)
	}
	ok := append([]byte{0x98, byte(MaxItems - 1)}, bytes.Repeat([]byte{0}, MaxItems-1)...)
	if _, err := Decode(ok); err != nil {
		t.Fatalf("an array of MaxItems-1 items: %v", err)
	}
}

// Hostile shapes (S-KEY-GATE Step 24): each refused, fast, without
// allocating what it declares.
func TestCBORHostile(t *testing.T) {
	cases := []struct {
		name string
		in   []byte
	}{
		{"4 KiB of nested arrays", bytes.Repeat([]byte{0x81}, MaxInput)},
		{"a map declaring 2^32 pairs", h(t, "bb0000000100000000")},
		{"a byte string declaring 2^63 bytes", h(t, "5b8000000000000000")},
		{"an array declaring 2^63-1 items", h(t, "9b7fffffffffffffff")},
		{"the same key twice, different values", h(t, "a2 01 01 01 02")},
		{"a 1-byte integer in 8 bytes", h(t, "1b0000000000000001")},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var err error
			allocs := testing.AllocsPerRun(10, func() { _, err = Decode(c.in) })
			if err == nil {
				t.Fatal("accepted")
			}
			// The fastest of a few: what the decoder needs, not what a loaded
			// machine adds to one of them.
			fastest := time.Hour
			for range 50 {
				start := time.Now()
				_, _ = Decode(c.in)
				fastest = min(fastest, time.Since(start))
			}
			if fastest > time.Millisecond {
				t.Errorf("took %v", fastest)
			}
			if allocs > 64 {
				t.Errorf("%v allocations", allocs)
			}
		})
	}
}

// The largest legal inputs stay well under 64 KiB of allocation.
func TestCBORAllocationCap(t *testing.T) {
	big := []struct {
		name string
		in   []byte
	}{
		{"a byte string of 4090 bytes", append(h(t, "590ffa"), bytes.Repeat([]byte{7}, 4090)...)},
		{"an array of MaxItems-1 ints", append([]byte{0x98, byte(MaxItems - 1)}, bytes.Repeat([]byte{0x01}, MaxItems-1)...)},
	}
	for _, c := range big {
		var ms1, ms2 runtimeMem
		ms1.read()
		for i := 0; i < 100; i++ {
			if _, err := Decode(c.in); err != nil {
				t.Fatalf("%s: %v", c.name, err)
			}
		}
		ms2.read()
		if per := (ms2.bytes - ms1.bytes) / 100; per > 64<<10 {
			t.Errorf("%s: %d bytes a decode", c.name, per)
		}
	}
}
