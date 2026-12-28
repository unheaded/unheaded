// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package main

import (
	"math"
	"testing"
)

// ─── parseHexErr ────────────────────────────────────────────────────────────

func TestParseHexErr_AcceptsLowerAndUpperPrefix(t *testing.T) {
	t.Parallel()
	cases := map[string]uint64{
		"0xCAFE":           0xCAFE,
		"0XCAFE":           0xCAFE,
		"CAFE":             0xCAFE,
		"cafe":             0xCAFE,
		"0xCAFEBABE":       0xCAFEBABE,
		"0":                0,
		"FFFFFFFFFFFFFFFF": 0xFFFFFFFFFFFFFFFF, // u64 max
	}
	for input, want := range cases {
		got, err := parseHexErr(input)
		if err != nil {
			t.Errorf("parseHexErr(%q) errored: %v", input, err)
			continue
		}
		if got != want {
			t.Errorf("parseHexErr(%q) = 0x%X, want 0x%X", input, got, want)
		}
	}
}

func TestParseHexErr_RejectsInvalidHex(t *testing.T) {
	t.Parallel()
	for _, input := range []string{
		"",
		"0x",                  // prefix only — empty after strip
		"GHIJ",                // non-hex chars
		"0xZZZZ",              // non-hex chars w/ prefix
		"0x10000000000000000", // overflows u64 (>16 hex digits)
		"-1",                  // negative not supported
	} {
		_, err := parseHexErr(input)
		if err == nil {
			t.Errorf("parseHexErr(%q) should error, got nil", input)
		}
	}
}

// S-ASCEND-2 E3: east's P2P interface has only a link-local IPv6 address, and
// the Gjallarhorn observer parses IPv6 only, so a unicast reverify must be
// able to target fe80::…%iface.
func TestUnicastAddr(t *testing.T) {
	a, err := unicastAddr("fe80::1%eth9")
	if err != nil {
		t.Fatal(err)
	}
	if a.Zone != "eth9" || a.IP.String() != "fe80::1" || a.Port != gjallarhornPort || a.IP.To4() != nil || !a.IP.IsLinkLocalUnicast() {
		t.Fatalf("zoned link-local: %+v", a)
	}
	if a, err := unicastAddr("fd00:1ab::b"); err != nil || a.Zone != "" || a.IP.String() != "fd00:1ab::b" {
		t.Fatalf("ULA literal: %+v %v", a, err)
	}
	if a, err := unicastAddr("192.168.13.1"); err != nil || a.IP.To4() == nil {
		t.Fatalf("IPv4 literal: %+v %v", a, err)
	}
	if _, err := unicastAddr("fd00:1ab::b%eth9"); err == nil {
		t.Fatal("a zone on a non-link-local address must be refused")
	}
	if a, err := unicastAddr("localhost%eth9"); err == nil {
		t.Fatalf("a zone on a name must be refused: %v", a)
	}
}

// ─── clusterID32 ────────────────────────────────────────────────────────────

// The packet's field is 32 bits. An ID that does not fit is refused rather
// than sent to whichever cluster its low bits name.
func TestClusterID32(t *testing.T) {
	t.Parallel()
	if got, err := clusterID32(math.MaxUint32); err != nil || got != math.MaxUint32 {
		t.Errorf("clusterID32(max) = %d, %v", got, err)
	}
	if got, err := clusterID32(math.MaxUint32 + 2); err == nil {
		t.Errorf("clusterID32 past 32 bits = %d, want an error", got)
	}
}
