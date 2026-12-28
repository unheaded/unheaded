// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package ports

import (
	"testing"
)

// allPorts is every port constant of ports.go but the ends of the customer
// range.
func allPorts(t *testing.T) map[string]int {
	t.Helper()
	all := portConstants(t)
	delete(all, "CustomerStart")
	delete(all, "CustomerEnd")
	if len(all) < 50 {
		t.Fatalf("only %d constants read from ports.go", len(all))
	}
	return all
}

func TestNoDuplicatePorts(t *testing.T) {
	seen := make(map[int]string)
	for name, port := range allPorts(t) {
		if existing, ok := seen[port]; ok {
			t.Errorf("DUPLICATE PORT %d: %s and %s", port, existing, name)
		}
		seen[port] = name
	}
}

func TestAllPortsInDoomRange(t *testing.T) {
	const (
		doomLo = 16666
		doomHi = 26666
	)
	for name, port := range allPorts(t) {
		if port < doomLo || port > doomHi {
			t.Errorf("Port %s=%d outside Doom Range (%d-%d)", name, port, doomLo, doomHi)
		}
	}
}

// TestUPCTtyBridgeInUserAppBand asserts the ASCEND-LINUX bridge sits in the
// 26000-26666 user-app band per pkg/ports/ports.go's "Customer Apps" comment.
func TestUPCTtyBridgeInUserAppBand(t *testing.T) {
	if UPCTtyBridge < CustomerStart || UPCTtyBridge > CustomerEnd {
		t.Errorf("UPCTtyBridge=%d not in user-app band [%d, %d]",
			UPCTtyBridge, CustomerStart, CustomerEnd)
	}
}

// TestUPCCartridgeMetricsInUserAppBand: the cartridge metrics listener
// (ADR-108) sits in the 26000-26666 user-app band like the tty bridge.
func TestUPCCartridgeMetricsInUserAppBand(t *testing.T) {
	if UPCCartridgeMetrics < CustomerStart || UPCCartridgeMetrics > CustomerEnd {
		t.Errorf("UPCCartridgeMetrics=%d not in user-app band [%d, %d]",
			UPCCartridgeMetrics, CustomerStart, CustomerEnd)
	}
}

// TestCustomerRangeBoundsConsistent ensures CustomerStart < CustomerEnd
// and both sit at the high end of the Doom Range.
func TestCustomerRangeBoundsConsistent(t *testing.T) {
	if CustomerStart >= CustomerEnd {
		t.Errorf("CustomerStart=%d should be < CustomerEnd=%d", CustomerStart, CustomerEnd)
	}
	if CustomerEnd != 26666 {
		t.Errorf("CustomerEnd=%d should equal 26666 (top of Doom Range)", CustomerEnd)
	}
}

func TestDefaultAddr(t *testing.T) {
	got := DefaultAddr(19000)
	if got != ":19000" {
		t.Errorf("DefaultAddr(19000) = %q, want %q", got, ":19000")
	}
}

func TestLoopbackAddr(t *testing.T) {
	if got := LoopbackAddr(19132); got != "127.0.0.1:19132" {
		t.Errorf("LoopbackAddr = %q", got)
	}
}

func TestDefaultWotanGRPC(t *testing.T) {
	got := DefaultWotanGRPC()
	if got != "localhost:18001" {
		t.Errorf("DefaultWotanGRPC() = %q, want %q", got, "localhost:18001")
	}
}

func TestDefaultWotanHTTP(t *testing.T) {
	got := DefaultWotanHTTP()
	if got != "http://localhost:18000" {
		t.Errorf("DefaultWotanHTTP() = %q, want %q", got, "http://localhost:18000")
	}
}

func TestPortOf(t *testing.T) {
	for addr, want := range map[string]int{
		":19006": 19006, "0.0.0.0:17000": 17000, "[::]:20000": 20000,
		"": 17000, "19006": 17000, ":0": 17000, ":http": 17000, ":70000": 17000,
	} {
		if got := PortOf(addr, 17000); got != want {
			t.Errorf("PortOf(%q) = %d, want %d", addr, got, want)
		}
	}
}

// DP-712: 20105 stays SophiaEye; 20107 and 20108 are published by
// deploy/sophia-eye; Zhen's own ports start at 20110.
func TestZhenPorts(t *testing.T) {
	if ZhenVor != 20110 || ZhenAgentd != 20111 {
		t.Fatalf("got %d %d", ZhenVor, ZhenAgentd)
	}
	// ADR-138: the UI keeps the port its bookmarks have; the front's metrics
	// take the next free Zhen port.
	if ZhenWebUI != 20103 || ZhenUIFrontMetrics != 20112 {
		t.Fatalf("got %d %d", ZhenWebUI, ZhenUIFrontMetrics)
	}
}
