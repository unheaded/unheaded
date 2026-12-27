// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

// correlator.go — Cross-correlation engine for packet trace events.
//
// PacketCorrelator matches trace entries by 5-tuple to build bidirectional
// flow records. It detects request/response pairs, measures round-trip
// latency, and identifies anomalous flows.
//
// The correlation algorithm:
//  1. Incoming trace entries are indexed by FiveTuple.
//  2. When an entry opens a new direction whose reverse already exists, it
//     is the first response: compute RTT and emit one CorrelatedFlow.
//  3. Stale flows are garbage-collected after a configurable TTL.

package main

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"unheaded/pkg/metrics/auto"
	"unheaded/pkg/metrics/prom"
)

// ── Prometheus metrics for correlator ───────────────────────────────────────

var (
	correlatorFlowsActive = auto.NewGauge(prom.GaugeOpts{
		Name: "trace_correlator_flows_active",
		Help: "Number of in-flight flows being tracked",
	})

	correlatorFlowsMatched = auto.NewCounter(prom.CounterOpts{
		Name: "trace_correlator_flows_matched_total",
		Help: "Number of bidirectional flows successfully correlated",
	})

	correlatorFlowsExpired = auto.NewCounter(prom.CounterOpts{
		Name: "trace_correlator_flows_expired_total",
		Help: "Number of flows expired by GC",
	})

	correlatorDropped = auto.NewCounterVec(prom.CounterOpts{
		Name: "trace_correlator_dropped_total",
		Help: "Packets not tracked because the flow table was full (table), and matched flows not handed on because the output was (output)",
	}, []string{"reason"})

	correlatorRTTHistogram = auto.NewHistogram(prom.HistogramOpts{
		Name:    "trace_correlator_rtt_seconds",
		Help:    "Observed round-trip times for correlated flows",
		Buckets: []float64{0.0001, 0.0005, 0.001, 0.005, 0.01, 0.05, 0.1, 0.5, 1.0},
	})
)

// ── Flow tracking types ─────────────────────────────────────────────────────

// FlowDirection indicates which direction of a bidirectional flow an entry belongs to.
type FlowDirection uint8

const (
	FlowForward FlowDirection = iota // Client -> Server (initial direction)
	FlowReverse                      // Server -> Client (response direction)
)

// TrackedFlow represents a unidirectional flow being tracked.
type TrackedFlow struct {
	FiveTuple   FiveTuple     `json:"five_tuple"`
	FirstSeen   uint64        `json:"first_seen_ns"`
	LastSeen    uint64        `json:"last_seen_ns"`
	PacketCount uint64        `json:"packet_count"`
	ByteCount   uint64        `json:"byte_count"`
	TraceID     [16]byte      `json:"trace_id"`
	Direction   FlowDirection `json:"direction"`
	LastEntry   *TraceEntry   `json:"-"` // Most recent entry (not serialized)
}

// CorrelatedFlow represents a matched bidirectional flow with RTT measurement.
type CorrelatedFlow struct {
	Forward   *TrackedFlow `json:"forward"`
	Reverse   *TrackedFlow `json:"reverse"`
	RTTNS     uint64       `json:"rtt_ns"`  // Round-trip time in nanoseconds
	Matched   bool         `json:"matched"` // True if bidirectional match found
	MatchedAt uint64       `json:"matched_at_ns"`
}

// RTTDuration returns the RTT as a time.Duration.
func (cf *CorrelatedFlow) RTTDuration() time.Duration {
	return time.Duration(cf.RTTNS) * time.Nanosecond // #nosec G115 -- a measured RTT, far below 292 years
}

// ── PacketCorrelator ────────────────────────────────────────────────────────

// PacketCorrelatorConfig controls the correlator behavior.
type PacketCorrelatorConfig struct {
	// FlowTTL is how long to keep unmatched flows before GC.
	FlowTTL time.Duration

	// MaxFlows bounds the flow table; a packet of a new flow beyond it is
	// counted and not tracked. The addresses come from the network, so
	// without a bound a scan or a flood of made-up sources fills the memory
	// within FlowTTL. 0: defaultMaxFlows.
	MaxFlows int

	// GCInterval is how often to run garbage collection.
	GCInterval time.Duration

	// OutputBufferSize is the capacity of the correlated flow output channel.
	OutputBufferSize int
}

// defaultMaxFlows is what flow_tracker's own map holds.
const defaultMaxFlows = 65536

// DefaultPacketCorrelatorConfig returns sensible defaults.
func DefaultPacketCorrelatorConfig() PacketCorrelatorConfig {
	return PacketCorrelatorConfig{
		FlowTTL:          30 * time.Second,
		MaxFlows:         defaultMaxFlows,
		GCInterval:       5 * time.Second,
		OutputBufferSize: 4096,
	}
}

// PacketCorrelatorStats holds runtime counters.
type PacketCorrelatorStats struct {
	EntriesProcessed uint64 `json:"entries_processed"`
	FlowsCreated     uint64 `json:"flows_created"`
	FlowsMatched     uint64 `json:"flows_matched"`
	FlowsExpired     uint64 `json:"flows_expired"`
	GCCycles         uint64 `json:"gc_cycles"`
}

// PacketCorrelator matches trace entries by 5-tuple into bidirectional flows.
type PacketCorrelator struct {
	config PacketCorrelatorConfig
	stats  PacketCorrelatorStats

	mu    sync.Mutex
	flows map[FiveTuple]*TrackedFlow
	out   chan *CorrelatedFlow
}

// ttlNanos gives a TTL in the nanoseconds olderThan compares. A TTL below zero
// counts as zero: converted as it stands, it would be a TTL no flow ever reaches.
func ttlNanos(ttl time.Duration) uint64 {
	if ttl < 0 {
		return 0
	}
	return uint64(ttl.Nanoseconds()) // #nosec G115 -- negative is handled above
}

// NewPacketCorrelator creates a new correlator.
func NewPacketCorrelator(config PacketCorrelatorConfig) *PacketCorrelator {
	if config.MaxFlows <= 0 {
		config.MaxFlows = defaultMaxFlows
	}
	return &PacketCorrelator{
		config: config,
		flows:  make(map[FiveTuple]*TrackedFlow),
		out:    make(chan *CorrelatedFlow, config.OutputBufferSize),
	}
}

// Add processes a trace entry and attempts cross-correlation.
func (pc *PacketCorrelator) Add(entry *TraceEntry) {
	pc.mu.Lock()
	defer pc.mu.Unlock()

	atomic.AddUint64(&pc.stats.EntriesProcessed, 1)

	ft := entry.FiveTuple()
	reverseFT := ft.Reverse()

	// Check for existing flow in forward direction
	flow, exists := pc.flows[ft]
	if exists {
		// Update existing flow
		flow.LastSeen = entry.TimestampNS
		flow.PacketCount++
		flow.ByteCount += uint64(entry.PacketLen)
		flow.LastEntry = entry
		return
	}

	if len(pc.flows) >= pc.config.MaxFlows {
		correlatorDropped.WithLabelValues("table").Inc()
		return
	}

	// Create new flow
	flow = &TrackedFlow{
		FiveTuple:   ft,
		FirstSeen:   entry.TimestampNS,
		LastSeen:    entry.TimestampNS,
		PacketCount: 1,
		ByteCount:   uint64(entry.PacketLen),
		TraceID:     entry.TraceID,
		Direction:   FlowForward,
		LastEntry:   entry,
	}
	pc.flows[ft] = flow
	atomic.AddUint64(&pc.stats.FlowsCreated, 1)
	correlatorFlowsActive.Set(float64(len(pc.flows)))

	// The first packet of a direction whose reverse is already tracked is
	// the first response (SYN-ACK to the SYN): RTT is its time minus the
	// request's first packet, and the pair is emitted once, here. It used
	// to be emitted on every later packet with RTT = now - first request,
	// i.e. the flow's age: 850 ms "RTTs" on loopback on east, a third of
	// all traces.* records.
	reverseFlow, reverseExists := pc.flows[reverseFT]
	if !reverseExists {
		return
	}
	flow.Direction = FlowReverse
	var rttNS uint64
	if entry.TimestampNS > reverseFlow.FirstSeen {
		rttNS = entry.TimestampNS - reverseFlow.FirstSeen
	}

	// Copies: later packets update the tracked flows under pc.mu while the
	// publisher marshals this record without it.
	request, response := *reverseFlow, *flow
	request.LastEntry, response.LastEntry = nil, nil
	correlated := &CorrelatedFlow{
		Forward:   &request,
		Reverse:   &response,
		RTTNS:     rttNS,
		Matched:   true,
		MatchedAt: entry.TimestampNS,
	}

	// Emit correlated flow (non-blocking)
	select {
	case pc.out <- correlated:
		atomic.AddUint64(&pc.stats.FlowsMatched, 1)
		correlatorFlowsMatched.Inc()
		if rttNS > 0 {
			correlatorRTTHistogram.Observe(float64(rttNS) / 1e9)
		}
	default:
		correlatorDropped.WithLabelValues("output").Inc()
	}
}

// CorrelatedFlows returns the channel of matched bidirectional flows.
func (pc *PacketCorrelator) CorrelatedFlows() <-chan *CorrelatedFlow {
	return pc.out
}

// GC removes flows that have not been updated within the TTL.
// Returns the number of flows removed.
func (pc *PacketCorrelator) GC(nowNS uint64) int {
	pc.mu.Lock()
	defer pc.mu.Unlock()

	atomic.AddUint64(&pc.stats.GCCycles, 1)

	ttlNS := ttlNanos(pc.config.FlowTTL)
	removed := 0

	for ft, flow := range pc.flows {
		if olderThan(nowNS, flow.LastSeen, ttlNS) {
			delete(pc.flows, ft)
			removed++
		}
	}

	if removed > 0 {
		atomic.AddUint64(&pc.stats.FlowsExpired, uint64(removed))
		correlatorFlowsExpired.Add(float64(removed))
		correlatorFlowsActive.Set(float64(len(pc.flows)))
	}

	return removed
}

// Len returns the number of currently tracked flows.
func (pc *PacketCorrelator) Len() int {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	return len(pc.flows)
}

// Stats returns a snapshot of correlator statistics.
func (pc *PacketCorrelator) Stats() PacketCorrelatorStats {
	return PacketCorrelatorStats{
		EntriesProcessed: atomic.LoadUint64(&pc.stats.EntriesProcessed),
		FlowsCreated:     atomic.LoadUint64(&pc.stats.FlowsCreated),
		FlowsMatched:     atomic.LoadUint64(&pc.stats.FlowsMatched),
		FlowsExpired:     atomic.LoadUint64(&pc.stats.FlowsExpired),
		GCCycles:         atomic.LoadUint64(&pc.stats.GCCycles),
	}
}

// RunGC starts a background goroutine that periodically garbage-collects
// stale flows. Blocks until ctx is cancelled.
func (pc *PacketCorrelator) RunGC(ctx context.Context) {
	ticker := time.NewTicker(pc.config.GCInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			removed := pc.GC(ktimeNow())
			if removed > 0 {
				// Logged at debug level to avoid noise
				_ = removed
			}
		}
	}
}
