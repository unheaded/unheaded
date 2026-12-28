// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package main

import (
	"context"
	"fmt"
	"sync"
)

// ── MockBPFLoader ───────────────────────────────────────────────────────────

// MockBPFLoader provides an in-memory BPF loader for testing without kernel.
type MockBPFLoader struct {
	mu             sync.Mutex
	loaded         bool
	attached       bool
	iface          string
	programPath    string
	statsMap       *MockMapReader
	flowMap        *MockMapReader
	latencyMap     *MockMapReader
	packetEventsCh chan []byte // optional: set by test to simulate ringbuf
	closed         bool
}

// NewMockBPFLoader creates a new mock loader with empty maps.
func NewMockBPFLoader() *MockBPFLoader {
	return &MockBPFLoader{
		statsMap:   NewMockMapReader(),
		flowMap:    NewMockMapReader(),
		latencyMap: NewMockMapReader(),
	}
}

func (m *MockBPFLoader) Load(programPath string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return fmt.Errorf("loader closed")
	}
	m.programPath = programPath
	m.loaded = true
	return nil
}

func (m *MockBPFLoader) AttachXDP(iface string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.loaded {
		return fmt.Errorf("program not loaded")
	}
	if m.closed {
		return fmt.Errorf("loader closed")
	}
	m.iface = iface
	m.attached = true
	return nil
}

func (m *MockBPFLoader) GetStatsMap() MapReader {
	return m.statsMap
}

func (m *MockBPFLoader) GetFlowStateMap() MapReader {
	return m.flowMap
}

func (m *MockBPFLoader) GetLatencyMap() MapReader {
	return m.latencyMap
}

func (m *MockBPFLoader) GetPacketEventsCh(_ context.Context) (<-chan []byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.packetEventsCh == nil {
		return nil, fmt.Errorf("mock loader has no PACKET_EVENTS ring buffer")
	}
	return m.packetEventsCh, nil
}

func (m *MockBPFLoader) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	m.attached = false
	return nil
}

// IsLoaded returns whether the program has been loaded.
func (m *MockBPFLoader) IsLoaded() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.loaded
}

// IsAttached returns whether the program is attached to an interface.
func (m *MockBPFLoader) IsAttached() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.attached
}

// Interface returns the interface name the program is attached to.
func (m *MockBPFLoader) Interface() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.iface
}

// ── MockMapReader ───────────────────────────────────────────────────────────

// MockMapReader provides in-memory BPF map storage for testing.
type MockMapReader struct {
	mu      sync.Mutex
	entries map[string][]byte // key hex -> value bytes
}

// NewMockMapReader creates a new empty mock map.
func NewMockMapReader() *MockMapReader {
	return &MockMapReader{
		entries: make(map[string][]byte),
	}
}

func (m *MockMapReader) Iterate(fn func(key, value []byte) error) error {
	m.mu.Lock()
	// Copy entries to avoid holding lock during callback
	entries := make(map[string][]byte, len(m.entries))
	for k, v := range m.entries {
		entries[k] = v
	}
	m.mu.Unlock()

	for k, v := range entries {
		key := []byte(k)
		if err := fn(key, v); err != nil {
			return err
		}
	}
	return nil
}

func (m *MockMapReader) Lookup(key []byte) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.entries[string(key)]
	if !ok {
		return nil, nil
	}
	// Return a copy
	result := make([]byte, len(v))
	copy(result, v)
	return result, nil
}

func (m *MockMapReader) Delete(key []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.entries, string(key))
	return nil
}

func (m *MockMapReader) Len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.entries)
}

// Insert adds a key-value pair to the mock map (test helper).
func (m *MockMapReader) Insert(key, value []byte) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v := make([]byte, len(value))
	copy(v, value)
	m.entries[string(key)] = v
}

// NativeBPFLoader is implemented in loader_native.go (linux build tag).
// It bridges BPFLoader to pkg/ebpf.NativeLoader for production BPF operations.
