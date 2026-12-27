// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package wotanClient

import (
	"sync"
	"testing"
)

// ============================================================================
// S77 BUG #19: Wotan degradation/recovery transport state transitions
// Verifies that degradeToHTTP() and ProbeGRPC() correctly update transport
// state.
// ============================================================================

func TestDegradeToHTTP_SetsTransportState(t *testing.T) {
	c, err := NewClient("localhost:18000")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	// Simulate a healthy gRPC state
	c.transportMu.Lock()
	c.transport = TransportGRPC
	c.grpcHealthy = true
	c.transportMu.Unlock()

	// Degrade — should flip to HTTP
	c.degradeToHTTP()

	if c.Transport() != TransportHTTP {
		t.Errorf("after degradeToHTTP: Transport() = %v, want TransportHTTP", c.Transport())
	}
	if c.IsGRPCHealthy() {
		t.Error("after degradeToHTTP: IsGRPCHealthy() = true, want false")
	}
}

func TestDegradeToHTTP_Idempotent(t *testing.T) {
	c, err := NewClient("localhost:18000")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	// Start degraded (as NewClient does — no gRPC configured)
	c.transportMu.Lock()
	c.transport = TransportHTTP
	c.grpcHealthy = false
	c.transportMu.Unlock()

	// Degrade again: nothing changes
	c.degradeToHTTP()

	if c.Transport() != TransportHTTP {
		t.Errorf("idempotent degradeToHTTP: Transport() = %v, want TransportHTTP", c.Transport())
	}
	if c.IsGRPCHealthy() {
		t.Error("idempotent degradeToHTTP: IsGRPCHealthy() = true, want false")
	}
}

func TestDegradeToHTTP_ConcurrentSafe(t *testing.T) {
	c, err := NewClient("localhost:18000")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	c.transportMu.Lock()
	c.transport = TransportGRPC
	c.grpcHealthy = true
	c.transportMu.Unlock()

	const goroutines = 100
	var wg sync.WaitGroup
	wg.Add(goroutines)
	for i := 0; i < goroutines; i++ {
		go func() {
			defer wg.Done()
			c.degradeToHTTP()
		}()
	}
	wg.Wait()

	if c.Transport() != TransportHTTP {
		t.Errorf("concurrent degradeToHTTP: Transport() = %v, want TransportHTTP", c.Transport())
	}
	if c.IsGRPCHealthy() {
		t.Error("concurrent degradeToHTTP: IsGRPCHealthy() = true, want false")
	}
}

func TestProbeGRPC_NoAddrReturnsError(t *testing.T) {
	c, err := NewClient("localhost:18000")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	// No grpcAddr set — probe should fail
	err = c.ProbeGRPC()
	if err == nil {
		t.Error("ProbeGRPC with no gRPC address should return error")
	}
}

func TestTransportState_String(t *testing.T) {
	tests := []struct {
		state TransportState
		want  string
	}{
		{TransportHTTP, "HTTP"},
		{TransportGRPC, "gRPC"},
		{TransportState(99), "unknown"},
	}
	for _, tt := range tests {
		if got := tt.state.String(); got != tt.want {
			t.Errorf("TransportState(%d).String() = %q, want %q", tt.state, got, tt.want)
		}
	}
}

func TestNewClientWithGRPC_InvalidAddrs(t *testing.T) {
	tests := []struct {
		name     string
		httpAddr string
		grpcAddr string
	}{
		{"empty HTTP", "", "localhost:18001"},
		{"empty gRPC", "localhost:18000", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := NewClientWithGRPC(tt.httpAddr, tt.grpcAddr)
			if err == nil {
				t.Error("expected error for invalid address")
			}
		})
	}
}

// ============================================================================
// S77 BUG #25: RWMutex double-check locking in getOrCreateGRPCClient
// Verifies that concurrent calls return the same client instance and that
// the RWMutex fast-path works correctly.
// ============================================================================

func TestGetOrCreateGRPCClient_RWMutexFastPath(t *testing.T) {
	c, err := NewClient("localhost:18000")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.grpcAddr = "localhost:18001"

	// First call — creates client (slow path, write lock)
	client1, err1 := c.getOrCreateGRPCClient()

	// Second call — should use fast path (read lock), return same pointer
	client2, err2 := c.getOrCreateGRPCClient()

	if err1 != nil || err2 != nil {
		t.Fatalf("err1=%v, err2=%v", err1, err2)
	}
	if client1 == nil || client1 != client2 {
		t.Errorf("fast path returned different client: %p vs %p", client1, client2)
	}
}

func TestGetOrCreateGRPCClient_NoAddr(t *testing.T) {
	c, err := NewClient("localhost:18000")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	// grpcAddr is empty — should fail
	_, err = c.getOrCreateGRPCClient()
	if err == nil {
		t.Error("expected error when grpcAddr is empty")
	}
}
