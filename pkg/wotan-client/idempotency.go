// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

// Package wotanClient — idempotency cache for duplicate message detection.
//
// IdempotencyCache tracks processed message IDs so that duplicate deliveries
// (from retries or network hiccups) are detected and return the cached result
// without re-processing. Entries expire after a configurable TTL (default 24h).

package wotanClient

import (
	"sync"
	"time"

	"unheaded/pkg/metrics/prom"
)

// Default idempotency settings.
const (
	DefaultIdempotencyTTL      = 24 * time.Hour
	idempotencyCleanupInterval = 10 * time.Minute
)

// Metrics for idempotency. Created unregistered, and registered by the first
// NewIdempotencyCache: a binary that never builds a cache must not publish
// "wotan_idempotency_entries 0", a constant that looks like a measurement.
// No production binary builds one as of 2026-09-24 (ADR-094 step 5).
var (
	wotanIdempotencyHits = prom.NewCounter(
		prom.CounterOpts{
			Name: "wotan_idempotency_hits_total",
			Help: "Total number of duplicate messages detected and rejected",
		},
	)
	wotanIdempotencyEntries = prom.NewGauge(
		prom.GaugeOpts{
			Name: "wotan_idempotency_entries",
			Help: "Current number of entries in the idempotency cache",
		},
	)
	registerIdempotencyMetrics sync.Once
)

// ProcessResult is the cached outcome of processing a message.
type ProcessResult struct {
	// Err is nil on success, or the processing error.
	Err error
	// Processed is the wall-clock time the message was first handled.
	Processed time.Time
}

// idempotencyEntry stores a cached result with an expiry time.
type idempotencyEntry struct {
	Result  ProcessResult
	Expires time.Time
}

// IdempotencyCache provides at-most-once processing for messages identified
// by a unique ID. Duplicate IDs within the TTL window return the cached result.
type IdempotencyCache struct {
	mu      sync.Mutex
	entries map[string]idempotencyEntry
	ttl     time.Duration
	done    chan struct{}
}

// NewIdempotencyCache creates a cache with the given TTL.
// Call Stop() when done to halt the background cleanup goroutine.
func NewIdempotencyCache(ttl time.Duration) *IdempotencyCache {
	if ttl <= 0 {
		ttl = DefaultIdempotencyTTL
	}
	registerIdempotencyMetrics.Do(func() {
		prom.MustRegister(wotanIdempotencyHits, wotanIdempotencyEntries)
	})
	ic := &IdempotencyCache{
		entries: make(map[string]idempotencyEntry),
		ttl:     ttl,
		done:    make(chan struct{}),
	}
	go ic.cleanupLoop()
	return ic
}

// Check returns the cached result for a message ID if it exists and hasn't
// expired. Returns (result, true) on hit, (zero, false) on miss.
func (ic *IdempotencyCache) Check(messageID string) (ProcessResult, bool) {
	ic.mu.Lock()
	defer ic.mu.Unlock()

	entry, ok := ic.entries[messageID]
	if !ok {
		return ProcessResult{}, false
	}
	if time.Now().After(entry.Expires) {
		delete(ic.entries, messageID)
		wotanIdempotencyEntries.Dec()
		return ProcessResult{}, false
	}

	wotanIdempotencyHits.Inc()
	return entry.Result, true
}

// Record stores the processing result for a message ID.
// Subsequent Check calls with the same ID will return this result until TTL expires.
func (ic *IdempotencyCache) Record(messageID string, result ProcessResult) {
	ic.mu.Lock()
	defer ic.mu.Unlock()

	if result.Processed.IsZero() {
		result.Processed = time.Now()
	}

	_, existed := ic.entries[messageID]
	ic.entries[messageID] = idempotencyEntry{
		Result:  result,
		Expires: time.Now().Add(ic.ttl),
	}
	if !existed {
		wotanIdempotencyEntries.Inc()
	}
}

// Len returns the number of entries in the cache (including expired but not yet cleaned).
func (ic *IdempotencyCache) Len() int {
	ic.mu.Lock()
	defer ic.mu.Unlock()
	return len(ic.entries)
}

// Stop halts the background cleanup goroutine.
func (ic *IdempotencyCache) Stop() {
	select {
	case <-ic.done:
	default:
		close(ic.done)
	}
}

// cleanupLoop periodically removes expired entries.
func (ic *IdempotencyCache) cleanupLoop() {
	ticker := time.NewTicker(idempotencyCleanupInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ic.done:
			return
		case <-ticker.C:
			ic.cleanup()
		}
	}
}

// cleanup removes all expired entries.
func (ic *IdempotencyCache) cleanup() {
	ic.mu.Lock()
	defer ic.mu.Unlock()

	now := time.Now()
	removed := 0
	for id, entry := range ic.entries {
		if now.After(entry.Expires) {
			delete(ic.entries, id)
			removed++
		}
	}
	wotanIdempotencyEntries.Set(float64(len(ic.entries)))
}
