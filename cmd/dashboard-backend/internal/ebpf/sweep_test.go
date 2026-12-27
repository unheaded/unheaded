// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package ebpf

import (
	"testing"
	"time"
)

// A sample from before the clock was set back is in no window, and does not
// stay in memory until the clock has caught up.
func TestSweepSamplesFromAClockThatWasAhead(t *testing.T) {
	lh := NewLatencyHistogram(LatencyHistogramConfig{Windows: []time.Duration{time.Hour}})
	now := time.Now()
	sw := lh.windows[OpTcpSend][time.Hour]
	for at, ns := range map[time.Time]uint64{now.Add(3 * time.Hour).Round(0): 9000, now.Add(-time.Minute).Round(0): 10} {
		sw.add(latencySample{timestamp: at, latencyNs: ns, calls: 1, lowest: ns, highest: ns})
	}
	for name, p := range map[string]PercentileResult{"one": lh.GetPercentiles(OpTcpSend, time.Hour), "all": lh.GetCombinedPercentiles(time.Hour)} {
		if p.SampleCount != 1 || p.MaxNs != 10 {
			t.Errorf("%s: %+v", name, p)
		}
	}
	lh.Expire()
	if len(sw.samples) != 1 || sw.samples[0].latencyNs != 10 {
		t.Errorf("kept: %+v", sw.samples)
	}
}
