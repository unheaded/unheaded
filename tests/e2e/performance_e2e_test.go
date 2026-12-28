// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package e2e

import (
	"math"
	"runtime"
	"syscall"
	"testing"
	"time"

	"unheaded/pkg/trace"
)

// TestPerformance_TraceProcessingLatency bounds the CPU time of making a trace
// ID, reading its flow label and parsing it from hex.
func TestPerformance_TraceProcessingLatency(t *testing.T) {
	const iterations = 10000

	// Benchmark trace ID generation.
	t.Run("trace_id_generation", func(t *testing.T) {
		perOp := cpuPerOp(iterations, 25*time.Microsecond, func(i int) {
			id, err := trace.NewTraceID()
			if err != nil {
				t.Fatalf("Failed at iteration %d: %v", i, err)
			}
			if id.IsZero() {
				t.Fatalf("Zero trace ID at iteration %d", i)
			}
		})

		t.Logf("Trace ID generation: %d ops, %.0f ns/op of CPU", iterations, float64(perOp.Nanoseconds()))

		if perOp > 25*time.Microsecond {
			t.Errorf("Trace ID generation too slow: %v/op (max 25us)", perOp)
		}
	})

	// Benchmark flow label extraction.
	t.Run("flow_label_extraction", func(t *testing.T) {
		id := trace.MustNewTraceID()

		perOp := cpuPerOp(iterations, 100*time.Nanosecond, func(i int) {
			fl := id.FlowLabelHint()
			if fl > 0x000FFFFF {
				t.Fatalf("Invalid flow label: %x", fl)
			}
		})

		t.Logf("Flow label extraction: %d ops, %.0f ns/op of CPU", iterations, float64(perOp.Nanoseconds()))

		// Flow label extraction should be sub-100ns (just bit masking).
		if perOp > 100*time.Nanosecond {
			t.Errorf("Flow label extraction too slow: %v/op (max 100ns)", perOp)
		}
	})

	// Benchmark TraceID from hex string.
	t.Run("trace_id_from_hex", func(t *testing.T) {
		id := trace.MustNewTraceID()
		hexStr := id.String()

		perOp := cpuPerOp(iterations, 1*time.Microsecond, func(i int) {
			parsed, err := trace.TraceIDFromHex(hexStr)
			if err != nil {
				t.Fatalf("Failed at iteration %d: %v", i, err)
			}
			if parsed.IsZero() {
				t.Fatal("Parsed trace ID is zero")
			}
		})

		t.Logf("TraceID from hex: %d ops, %.0f ns/op of CPU", iterations, float64(perOp.Nanoseconds()))

		if perOp > 1*time.Microsecond {
			t.Errorf("TraceID from hex too slow: %v/op (max 1us)", perOp)
		}
	})
}

// cpuPerOp is the CPU time of this thread that one of n calls of f took, in
// the best of up to five rounds. The clock on the wall would count the time
// the machine gave to others.
func cpuPerOp(n int, limit time.Duration, f func(i int)) time.Duration {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	const rusageThread = 1
	used := func() time.Duration {
		var u syscall.Rusage
		if err := syscall.Getrusage(rusageThread, &u); err != nil {
			panic(err)
		}
		return time.Duration(u.Utime.Nano() + u.Stime.Nano())
	}
	best := time.Duration(math.MaxInt64)
	for round := 0; round < 5 && best > limit; round++ {
		start := used()
		for i := 0; i < n; i++ {
			f(i)
		}
		best = min(best, (used()-start)/time.Duration(n))
	}
	return best
}
