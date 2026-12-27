// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package ebpf

import (
	"math"
	"sort"
	"sync"
	"time"
)

// LatencyHistogramConfig configures the latency histogram tracker.
type LatencyHistogramConfig struct {
	Windows    []time.Duration // Time windows (default: 1s, 10s, 60s)
	MaxSamples int             // Max samples per window per operation
}

// LatencyHistogram tracks latency measurements per operation type
// across multiple sliding time windows.
type LatencyHistogram struct {
	config  LatencyHistogramConfig
	windows map[LatencyOperation]map[time.Duration]*slidingWindow
	mu      sync.RWMutex

	// Aggregate counters
	totalSamples map[LatencyOperation]uint64
}

// slidingWindow stores timestamped latency samples within a window.
type slidingWindow struct {
	samples    []latencySample
	maxSamples int
}

// latencySample is calls that took about latencyNs, the shortest lowest and
// the longest highest. One call is all three.
type latencySample struct {
	timestamp       time.Time
	latencyNs       uint64
	calls           uint64
	lowest, highest uint64
}

// samplesOf is what an event says, shortest first.
func samplesOf(e *LatencyEvent, at time.Time) []latencySample {
	out := make([]latencySample, 0, len(e.Buckets)+1)
	for _, b := range e.Buckets {
		if b[1] > 0 {
			out = append(out, latencySample{timestamp: at, latencyNs: b[0], calls: b[1], lowest: b[0], highest: b[0]})
		}
	}
	if len(out) == 0 {
		return append(out, latencySample{timestamp: at, latencyNs: e.LatencyNs, calls: 1, lowest: e.LatencyNs, highest: e.LatencyNs})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].latencyNs < out[j].latencyNs })
	// A bucket is near its calls; the ends are known exactly.
	if e.LowestNs > 0 {
		out[0].lowest = e.LowestNs
	}
	if e.HighestNs > 0 {
		out[len(out)-1].highest = e.HighestNs
	}
	return out
}

// mergeBack is how far back add looks for a sample to add to: the lengths of
// time there are in a moment of two hosts whose messages cross.
const mergeBack = 1024

// add takes a sample in. The collector's messages of one moment share their
// lengths of time, one message a process: they are kept together, or a busy
// host would push the older part of the window out.
func (sw *slidingWindow) add(s latencySample) {
	for i := len(sw.samples) - 1; i >= max(0, len(sw.samples)-mergeBack); i-- {
		if o := &sw.samples[i]; o.latencyNs == s.latencyNs && o.timestamp.Equal(s.timestamp) {
			o.calls += s.calls
			o.lowest, o.highest = min(o.lowest, s.lowest), max(o.highest, s.highest)
			return
		}
	}
	sw.samples = append(sw.samples, s)
	if len(sw.samples) > sw.maxSamples {
		sw.samples = sw.samples[len(sw.samples)-sw.maxSamples:]
	}
}

// NewLatencyHistogram creates a new latency histogram tracker.
func NewLatencyHistogram(config LatencyHistogramConfig) *LatencyHistogram {
	if len(config.Windows) == 0 {
		config.Windows = []time.Duration{1 * time.Second, 10 * time.Second, 60 * time.Second}
	}
	if config.MaxSamples == 0 {
		config.MaxSamples = 10000
	}

	ops := []LatencyOperation{OpTcpSend, OpTcpRecv, OpTcpConnect, OpTcpAccept}
	windows := make(map[LatencyOperation]map[time.Duration]*slidingWindow)
	totals := make(map[LatencyOperation]uint64)

	for _, op := range ops {
		windows[op] = make(map[time.Duration]*slidingWindow)
		for _, w := range config.Windows {
			windows[op][w] = &slidingWindow{
				samples:    make([]latencySample, 0, 256),
				maxSamples: config.MaxSamples,
			}
		}
		totals[op] = 0
	}

	return &LatencyHistogram{
		config:       config,
		windows:      windows,
		totalSamples: totals,
	}
}

// Ingest adds a latency event to all windows for its operation type.
func (lh *LatencyHistogram) Ingest(e *LatencyEvent) {
	lh.mu.Lock()
	defer lh.mu.Unlock()

	opWindows, ok := lh.windows[e.Operation]
	if !ok {
		return
	}

	for _, s := range samplesOf(e, observedAt(e.TimestampNs, time.Now())) {
		lh.totalSamples[e.Operation] += s.calls
		for _, sw := range opWindows {
			sw.add(s)
		}
	}
}

// in reports whether s is of the window that ends now. One stamped after now
// is from before the clock was set back: it stayed "the last second" until the
// clock had caught up with it.
func (s *latencySample) in(window time.Duration, now time.Time) bool {
	return s.timestamp.After(now.Add(-window)) && !s.timestamp.After(now)
}

// Expire removes samples outside each window's time range.
func (lh *LatencyHistogram) Expire() {
	lh.mu.Lock()
	defer lh.mu.Unlock()
	lh.expire(time.Now()) // read under the lock: what Ingest took before is not after it
}

// expire is Expire at a time; lh.mu is held.
func (lh *LatencyHistogram) expire(now time.Time) {

	for _, opWindows := range lh.windows {
		for windowDur, sw := range opWindows {
			// Filter, not a prefix cut: producer stamps need not arrive in
			// order (a replayed history, several producers).
			kept := sw.samples[:0]
			for _, s := range sw.samples {
				if s.in(windowDur, now) {
					kept = append(kept, s)
				}
			}
			clear(sw.samples[len(kept):])
			sw.samples = kept
		}
	}
}

// GetPercentiles returns P50/P90/P99 for a given operation and window.
func (lh *LatencyHistogram) GetPercentiles(op LatencyOperation, window time.Duration) PercentileResult {
	lh.mu.RLock()
	defer lh.mu.RUnlock()
	now := time.Now()

	opWindows, ok := lh.windows[op]
	if !ok {
		return PercentileResult{}
	}

	sw, ok := opWindows[window]
	if !ok {
		return PercentileResult{}
	}

	// Collect active samples
	var values []latencySample
	for _, s := range sw.samples {
		if s.in(window, now) {
			values = append(values, s)
		}
	}

	return summarize(window, values)
}

// GetCombinedPercentiles returns percentiles over every operation's samples
// in the window, taken together: the page's "global" numbers. A mean of
// per-operation p50s, or the largest per-operation p99, is not one.
func (lh *LatencyHistogram) GetCombinedPercentiles(window time.Duration) PercentileResult {
	lh.mu.RLock()
	defer lh.mu.RUnlock()
	now := time.Now()

	var values []latencySample
	for _, opWindows := range lh.windows {
		sw, ok := opWindows[window]
		if !ok {
			continue
		}
		for _, s := range sw.samples {
			if s.in(window, now) {
				values = append(values, s)
			}
		}
	}
	return summarize(window, values)
}

// summarize sorts values in place and returns their percentiles, over calls:
// a sample of a thousand calls weighs a thousand times one of a single call.
func summarize(window time.Duration, values []latencySample) PercentileResult {
	if len(values) == 0 {
		return PercentileResult{Window: window, SampleCount: 0}
	}

	sort.Slice(values, func(i, j int) bool { return values[i].latencyNs < values[j].latencyNs })

	calls, sum := uint64(0), 0.0
	lowest, highest := values[0].lowest, values[0].highest
	for _, s := range values {
		calls += s.calls
		sum += float64(s.latencyNs) * float64(s.calls)
		lowest, highest = min(lowest, s.lowest), max(highest, s.highest)
	}
	at := func(p float64) uint64 { return min(max(percentile(values, calls, p), lowest), highest) }
	return PercentileResult{
		Window:      window,
		SampleCount: calls,
		P50Ns:       at(0.50),
		P90Ns:       at(0.90),
		P99Ns:       at(0.99),
		MinNs:       lowest,
		MaxNs:       highest,
		MeanNs:      min(max(uint64(sum/float64(calls)), lowest), highest),
	}
}

// GetAllPercentiles returns percentiles for all operations and windows.
func (lh *LatencyHistogram) GetAllPercentiles() map[LatencyOperation][]PercentileResult {
	result := make(map[LatencyOperation][]PercentileResult)
	for _, op := range []LatencyOperation{OpTcpSend, OpTcpRecv, OpTcpConnect, OpTcpAccept} {
		var perOp []PercentileResult
		for _, w := range lh.config.Windows {
			perOp = append(perOp, lh.GetPercentiles(op, w))
		}
		result[op] = perOp
	}
	return result
}

// Stats returns aggregate latency histogram stats.
func (lh *LatencyHistogram) Stats() LatencyStats {
	lh.mu.RLock()
	defer lh.mu.RUnlock()

	totals := make(map[string]uint64)
	for op, count := range lh.totalSamples {
		totals[string(op)] = count
	}

	return LatencyStats{
		TotalSamples: totals,
		Windows:      lh.config.Windows,
	}
}

// PercentileResult holds computed percentile values.
type PercentileResult struct {
	Window      time.Duration `json:"window"`
	SampleCount uint64        `json:"sample_count"`
	P50Ns       uint64        `json:"p50_ns"`
	P90Ns       uint64        `json:"p90_ns"`
	P99Ns       uint64        `json:"p99_ns"`
	MinNs       uint64        `json:"min_ns"`
	MaxNs       uint64        `json:"max_ns"`
	MeanNs      uint64        `json:"mean_ns"`
}

// LatencyStats holds aggregate histogram stats.
type LatencyStats struct {
	TotalSamples map[string]uint64 `json:"total_samples"`
	Windows      []time.Duration   `json:"windows"`
}

// percentile is the time that p of the calls took at most; sorted holds calls
// of them.
func percentile(sorted []latencySample, calls uint64, p float64) uint64 {
	if len(sorted) == 0 {
		return 0
	}
	rank, seen := uint64(math.Ceil(p*float64(calls))), uint64(0)
	for _, s := range sorted {
		if seen += s.calls; seen >= rank {
			return s.latencyNs
		}
	}
	return sorted[len(sorted)-1].latencyNs
}
