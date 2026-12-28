// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

//go:build linux

package main

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"testing"

	ciliumebpf "github.com/cilium/ebpf"
)

// fakeBatchedMap is LATENCY_MAP without a kernel: entries handed out in
// batches of batchSize, or one at a time through walk.
type fakeBatchedMap struct {
	keys, values [][]byte
	batchSize    int

	batchErr   error // every batch call fails with it (ErrNotSupported: an old kernel)
	failAtCall int   // this batch call (1-based) delivers its entries and then fails
	walkErr    error

	pos        int
	batchCalls int
	walkCalls  int
}

var errMidSweep = errors.New("map changed under the read")

func (f *fakeBatchedMap) batch(first bool, visit func(key, value []byte)) (bool, error) {
	f.batchCalls++
	if f.batchErr != nil {
		return false, f.batchErr
	}
	if first {
		f.pos = 0
	}
	end := min(f.pos+f.batchSize, len(f.keys))
	for i := f.pos; i < end; i++ {
		visit(f.keys[i], f.values[i])
	}
	f.pos = end
	if f.batchCalls == f.failAtCall {
		return false, errMidSweep
	}
	return f.pos == len(f.keys), nil
}

func (f *fakeBatchedMap) walk(visit func(key, value []byte)) error {
	f.walkCalls++
	for i := range f.keys {
		visit(f.keys[i], f.values[i])
	}
	return f.walkErr
}

// latencyEntries builds n entries, one thread each, with the given sample
// count. keySize is LatencyTraceKeySize for a good map.
func latencyEntries(n, keySize int, samples uint64) (keys, values [][]byte) {
	keys, values = make([][]byte, n), make([][]byte, n)
	for i := range n {
		k := make([]byte, keySize)
		binary.LittleEndian.PutUint32(k[16:20], 1000)        // pid
		binary.LittleEndian.PutUint32(k[20:24], uint32(i+1)) // tid
		v := make([]byte, 0, LatencyEntrySize)
		for _, n := range []uint64{1500, 1000, 2000, samples, uint64(i)} { // latest, least, greatest, count, when
			v = binary.LittleEndian.AppendUint64(v, n)
		}
		keys[i], values[i] = k, v
	}
	return keys, values
}

// One sweep of a 10,000 entry map is three batch reads, not 20,000 system
// calls: the old sweep made two bpf() calls per entry, every 200 ms (FND-044).
func TestSweepBatches(t *testing.T) {
	keys, values := latencyEntries(10_000, LatencyTraceKeySize, 1)
	m := &fakeBatchedMap{keys: keys, values: values, batchSize: latencySweepBatch}
	s := newLatencySweeper(m)

	if err := s.sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	if m.batchCalls != 3 || m.walkCalls != 0 {
		t.Fatalf("batch calls = %d, walks = %d; want 3 and 0", m.batchCalls, m.walkCalls)
	}
}

// A kernel without batch lookups is read one entry at a time, and says so
// once, not on every sweep.
func TestSweepFallsBackWhenBatchUnsupported(t *testing.T) {
	keys, values := latencyEntries(50, LatencyTraceKeySize, 1)
	m := &fakeBatchedMap{keys: keys, values: values, batchSize: latencySweepBatch,
		batchErr: fmt.Errorf("map batch lookup: %w", ciliumebpf.ErrNotSupported)}
	s := newLatencySweeper(m)
	warned := 0
	s.w.onFallback = func(error) { warned++ }

	for range 3 {
		if err := s.sweep(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if m.walkCalls != 3 {
		t.Fatalf("walks = %d, want one per sweep (3)", m.walkCalls)
	}
	if m.batchCalls != 1 {
		t.Fatalf("batch calls = %d, want 1: an unsupported batch read is not retried every sweep", m.batchCalls)
	}
	if warned != 1 {
		t.Fatalf("fallback logged %d times, want once", warned)
	}
}

// West's state before the fix: an object with a 40-byte key under a binary
// that reads 24. Every entry was skipped by a bare continue and nothing
// counted it.
func TestSweepCountsDecodeErrors(t *testing.T) {
	keys, values := latencyEntries(7, 40, 1)
	m := &fakeBatchedMap{keys: keys, values: values, batchSize: latencySweepBatch}
	s := newLatencySweeper(m)
	before := latencyDecodeErrors.Value()

	if err := s.sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := latencyDecodeErrors.Value() - before; got != 7 {
		t.Fatalf("trace_collector_latency_decode_errors_total rose by %v, want 7", got)
	}

	// A short value is a decode error too.
	keys, values = latencyEntries(2, LatencyTraceKeySize, 1)
	values[1] = values[1][:32]
	m = &fakeBatchedMap{keys: keys, values: values, batchSize: latencySweepBatch}
	s = newLatencySweeper(m)
	before = latencyDecodeErrors.Value()
	if err := s.sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := latencyDecodeErrors.Value() - before; got != 1 {
		t.Fatalf("short value: decode errors +%v, want +1", got)
	}
}

// A sweep that failed part way did not count every entry: the gauge keeps the
// last complete count, and the failure is counted.
func TestSweepPartialLeavesTheGauge(t *testing.T) {
	keys, values := latencyEntries(300, LatencyTraceKeySize, 1)
	m := &fakeBatchedMap{keys: keys, values: values, batchSize: 100}
	s := newLatencySweeper(m)
	if err := s.sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	failed := latencyReaderErrors.WithLabelValues("sweep").Value()
	m.batchCalls, m.failAtCall = 0, 2
	if err := s.sweep(context.Background()); !errors.Is(err, errMidSweep) {
		t.Fatalf("err = %v, want the read's", err)
	}
	if got := latencyMapEntries.Value(); got != 300 {
		t.Errorf("entries gauge = %v after a partial sweep, want the last complete 300", got)
	}
	if got := latencyReaderErrors.WithLabelValues("sweep").Value() - failed; got != 1 {
		t.Errorf("latency_reader_errors_total rose by %v, want 1", got)
	}
}

// A cancelled sweep is a partial sweep.
func TestSweepStopsOnCancel(t *testing.T) {
	keys, values := latencyEntries(10_000, LatencyTraceKeySize, 1)
	m := &fakeBatchedMap{keys: keys, values: values, batchSize: latencySweepBatch}
	s := newLatencySweeper(m)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.sweep(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if m.batchCalls != 0 {
		t.Fatalf("batch calls = %d after cancel, want 0", m.batchCalls)
	}
}

func TestSweepSetsEntriesGauge(t *testing.T) {
	keys, values := latencyEntries(321, LatencyTraceKeySize, 0)
	m := &fakeBatchedMap{keys: keys, values: values, batchSize: 100}
	s := newLatencySweeper(m)
	if err := s.sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := latencyMapEntries.Value(); got != 321 {
		t.Fatalf("trace_collector_latency_map_entries = %v, want 321", got)
	}
}

// The real map, in the kernel: an LRU hash of the probe's layout, filled from
// here, read back through the adapter the collector uses. Needs root; the
// tests above cover the logic without it.
//
//	go test -c -o /tmp/tc.test ./cmd/trace-collector-go && sudo /tmp/tc.test -test.run TestSweepRealLRUMap -test.v
func TestSweepRealLRUMap(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root (CAP_BPF)")
	}
	const n = 10_000
	km, err := ciliumebpf.NewMap(&ciliumebpf.MapSpec{
		Type: ciliumebpf.LRUHash, KeySize: LatencyTraceKeySize, ValueSize: LatencyEntrySize, MaxEntries: 65536,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer km.Close()
	keys, values := latencyEntries(n, LatencyTraceKeySize, 1)
	for i := range keys {
		if err := km.Put(keys[i], values[i]); err != nil {
			t.Fatal(err)
		}
	}

	s := newLatencySweeper(newEBPFLatencyMap(km))
	s.w.onFallback = func(err error) { t.Fatalf("this kernel refused the batch read: %v", err) }
	before := latencyDecodeErrors.Value()
	if err := s.sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := latencyMapEntries.Value(); got != n {
		t.Fatalf("entries gauge = %v, want %d", got, n)
	}
	if got := latencyDecodeErrors.Value() - before; got != 0 {
		t.Fatalf("%v entries of the kernel's map are not the size this binary reads", got)
	}
}
