// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

//go:build linux

package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cilium/ebpf/ringbuf"
)

// rawLatencyEvent is an event as the probe writes it (ebpf/common
// LatencyEvent, 48 bytes).
func rawLatencyEvent(operation uint8, pid uint32, ns uint64) []byte {
	b := make([]byte, latencyEventSize)
	binary.NativeEndian.PutUint64(b[0:8], 12345) // the kernel's clock
	binary.NativeEndian.PutUint64(b[8:16], 7)    // trace, high
	binary.NativeEndian.PutUint64(b[16:24], uint64(pid))
	binary.NativeEndian.PutUint32(b[24:28], pid)
	binary.NativeEndian.PutUint32(b[28:32], pid+1)
	binary.NativeEndian.PutUint64(b[32:40], ns)
	b[40] = operation
	return b
}

type publishedLatency struct {
	Timestamp uint64            `json:"timestamp_ns"`
	Operation string            `json:"operation"`
	Latest    uint64            `json:"latency_ns"`
	Lowest    uint64            `json:"min_rtt_ns"`
	Most      uint64            `json:"max_rtt_ns"`
	Samples   uint64            `json:"samples"`
	PID       uint32            `json:"pid"`
	TID       uint32            `json:"tid"`
	Trace     map[string]uint64 `json:"trace_id"`
	Buckets   [][2]uint64       `json:"buckets"`
}

func collect(t *testing.T, perSec int) (*latencyCollector, func() []publishedLatency) {
	t.Helper()
	var raw [][]byte
	c := newLatencyCollector(perSec, func(b []byte) { raw = append(raw, b) })
	c.now = func() time.Time { return time.Unix(1_800_000_000, 5) }
	return c, func() []publishedLatency {
		t.Helper()
		c.count()
		c.emit(c.take(c.now()))
		out := make([]publishedLatency, len(raw))
		for i, b := range raw {
			if err := json.Unmarshal(b, &out[i]); err != nil {
				t.Fatal(err)
			}
		}
		raw = nil
		sort.Slice(out, func(i, j int) bool {
			return out[i].Operation+fmt.Sprint(out[i].PID) < out[j].Operation+fmt.Sprint(out[j].PID)
		})
		return out
	}
}

// Each operation under its own name: everything used to be tcp_send.
func TestLatencyKeepsItsOperation(t *testing.T) {
	c, flush := collect(t, 1000)
	for op, ns := range []uint64{100, 200, 300, 400} {
		c.add(rawLatencyEvent(uint8(op), 42, ns), c.now())
	}
	got := flush()
	want := map[string]uint64{"tcp_send": 100, "tcp_recv": 200, "tcp_connect": 300, "tcp_accept": 400}
	if len(got) != len(want) {
		t.Fatalf("%d messages: %+v", len(got), got)
	}
	for _, p := range got {
		if want[p.Operation] != p.Latest {
			t.Errorf("%s with %d ns, want %d", p.Operation, p.Latest, want[p.Operation])
		}
		if p.PID != 42 || p.TID != 43 || p.Trace["high"] != 7 || p.Trace["low"] != 42 || p.Timestamp != 1_800_000_000_000_000_005 {
			t.Errorf("%+v", p)
		}
	}
	if again := flush(); len(again) != 0 {
		t.Errorf("a window with nothing in it published %+v", again)
	}
}

func TestLatencyWindowAddsUp(t *testing.T) {
	c, flush := collect(t, 1000)
	for _, ns := range []uint64{500, 100, 900, 300} {
		c.add(rawLatencyEvent(1, 1, ns), c.now())
	}
	c.add(rawLatencyEvent(1, 2, 50), c.now())
	c.add(rawLatencyEvent(1, 1, 301), c.now())
	got := flush()
	if len(got) != 2 || got[0].Samples != 5 || got[0].Lowest != 100 || got[0].Most != 900 || got[0].Latest != 301 || got[1].Samples != 1 || got[1].Lowest != 50 {
		t.Fatalf("%+v", got)
	}
	// 300 and 301 ns are one length of time, the others each their own.
	if b := got[0].Buckets; len(b) != 4 || b[0] != [2]uint64{100, 1} || b[1] != [2]uint64{304, 2} || b[2] != [2]uint64{496, 1} || b[3] != [2]uint64{928, 1} {
		t.Errorf("buckets %v", b)
	}
}

// Every time lands within a sixteenth of itself, in order, and the number of
// lengths of time is small.
func TestLatencyBucket(t *testing.T) {
	seen, last := map[uint64]bool{}, uint64(0)
	for ns := uint64(0); ns < 1<<40; ns += 1 + ns/300 {
		b := latencyBucket(ns)
		if diff := max(b, ns) - min(b, ns); diff*16 > ns || b < last {
			t.Fatalf("%d ns is counted as %d (the one before as %d)", ns, b, last)
		}
		seen[b], last = true, b
	}
	if len(seen) > 8*40 {
		t.Errorf("%d buckets up to 18 minutes", len(seen))
	}
	if b := latencyBucket(1<<64 - 1); b < 1<<63 {
		t.Errorf("the longest time is %d", b)
	}
}

func TestLatencyRefusesWhatIsNoEvent(t *testing.T) {
	c, flush := collect(t, 1000)
	size, op := latencyEventsRefused.WithLabelValues("size").Value(), latencyEventsRefused.WithLabelValues("operation").Value()
	full := rawLatencyEvent(0, 1, 1)
	c.add(nil, c.now())
	c.add(full[:47], c.now())
	c.add(append(full, 0), c.now())
	c.add(rawLatencyEvent(4, 1, 1), c.now())
	c.add(rawLatencyEvent(255, 1, 1), c.now())
	if got := flush(); len(got) != 0 {
		t.Errorf("published %+v", got)
	}
	if d := latencyEventsRefused.WithLabelValues("size").Value() - size; d != 3 {
		t.Errorf("size refused %v, want 3", d)
	}
	if d := latencyEventsRefused.WithLabelValues("operation").Value() - op; d != 2 {
		t.Errorf("operation refused %v, want 2", d)
	}
}

func TestLatencyCapASecond(t *testing.T) {
	c, flush := collect(t, 10)
	at := time.Unix(1_800_000_000, 0)
	c.now = func() time.Time { return at }
	dropped, read := latencyEventsDropped.WithLabelValues("tcp_recv").Value(), latencyEventsRead.WithLabelValues("tcp_recv").Value()
	for range 25 {
		c.add(rawLatencyEvent(1, 1, 1), c.now())
	}
	at = at.Add(time.Second)
	for range 5 {
		c.add(rawLatencyEvent(1, 1, 1), c.now())
	}
	if got := flush(); len(got) != 1 || got[0].Samples != 15 {
		t.Errorf("%+v, want 10 samples of the first second and 5 of the next", got)
	}
	if d := latencyEventsDropped.WithLabelValues("tcp_recv").Value() - dropped; d != 15 {
		t.Errorf("dropped %v, want 15", d)
	}
	if d := latencyEventsRead.WithLabelValues("tcp_recv").Value() - read; d != 30 {
		t.Errorf("read %v, want 30", d)
	}
}

func TestLatencyGroupsAreBounded(t *testing.T) {
	c, flush := collect(t, 1<<30)
	dropped := latencyEventsDropped.WithLabelValues("tcp_send").Value()
	for i := range maxLatencyGroups + 100 {
		c.add(rawLatencyEvent(0, uint32(i), 1), c.now())
	}
	c.add(rawLatencyEvent(0, 5, 9), c.now()) // a group that is there goes on
	if got := flush(); len(got) != maxLatencyGroups {
		t.Errorf("%d groups, want %d", len(got), maxLatencyGroups)
	}
	if d := latencyEventsDropped.WithLabelValues("tcp_send").Value() - dropped; d != 100 {
		t.Errorf("dropped %v, want 100", d)
	}
}

// A flood of one operation takes nothing from the others (the review's R1).
func TestLatencyCapIsEachOperationsOwn(t *testing.T) {
	c, flush := collect(t, 10)
	for range 1000 {
		c.add(rawLatencyEvent(0, 1, 1), c.now())
	}
	c.add(rawLatencyEvent(2, 1, 5_000_000_000), c.now())
	got := flush()
	if len(got) != 2 || got[0].Operation != "tcp_connect" || got[0].Samples != 1 || got[1].Samples != 10 {
		t.Errorf("%+v", got)
	}
}

func TestLatencyBucketsAreBounded(t *testing.T) {
	c, flush := collect(t, 1<<30)
	dropped := latencyEventsDropped.WithLabelValues("tcp_send").Value()
	const groups = 600
	for pid := range uint32(groups) {
		for i := range 130 {
			c.add(rawLatencyEvent(0, pid, 16<<(i/8)+uint64(i%8)<<(1+i/8)), c.now())
		}
	}
	n, samples := 0, uint64(0)
	for _, p := range flush() {
		n += len(p.Buckets)
		samples += p.Samples
	}
	if n != maxLatencyBuckets || samples != maxLatencyBuckets {
		t.Errorf("%d buckets of %d calls, want %d", n, samples, maxLatencyBuckets)
	}
	if d := latencyEventsDropped.WithLabelValues("tcp_send").Value() - dropped; d != groups*130-maxLatencyBuckets {
		t.Errorf("dropped %v", d)
	}
	c.add(rawLatencyEvent(0, 1, 1), c.now())
	if got := flush(); len(got) != 1 {
		t.Errorf("the next window is full from the start: %+v", got)
	}
}

// Past the cap an event costs next to nothing: no allocation at all (R3).
func TestLatencyPastTheCapAllocatesNothing(t *testing.T) {
	c, _ := collect(t, 1)
	raw, now := rawLatencyEvent(0, 1, 1), c.now()
	c.add(raw, now)
	if n := testing.AllocsPerRun(1000, func() { c.add(raw, now) }); n != 0 {
		t.Errorf("%v allocations", n)
	}
}

// fakeRing hands out its records, then waits out each deadline as a ring
// with nothing on it does.
type fakeRing struct {
	records  [][]byte
	deadline time.Time
	fail     int
	failed   atomic.Int64
	closed   bool
	endless  atomic.Bool // its first record for ever
}

func (r *fakeRing) SetDeadline(t time.Time) { r.deadline = t }
func (r *fakeRing) ReadInto(rec *ringbuf.Record) error {
	if r.fail > 0 {
		r.fail--
		r.failed.Add(1)
		return errors.New("interrupted")
	}
	if r.endless.Load() {
		rec.RawSample = append(rec.RawSample[:0], r.records[0]...)
		time.Sleep(100 * time.Microsecond)
		return nil
	}
	if len(r.records) > 0 {
		rec.RawSample = append(rec.RawSample[:0], r.records[0]...)
		r.records = r.records[1:]
		return nil
	}
	if r.closed {
		return ringbuf.ErrClosed
	}
	time.Sleep(min(time.Until(r.deadline), 20*time.Millisecond))
	return os.ErrDeadlineExceeded
}

func TestLatencyRunPublishesEachWindow(t *testing.T) {
	got := make(chan []byte, 16)
	c := newLatencyCollector(1000, func(b []byte) { got <- b })
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.run(ctx, &fakeRing{records: [][]byte{rawLatencyEvent(1, 1, 10), rawLatencyEvent(1, 1, 20)}, fail: 1})
	}()
	select {
	case b := <-got:
		if !strings.Contains(string(b), `"samples":2`) || !strings.Contains(string(b), `"tcp_recv"`) {
			t.Errorf("%s", b)
		}
	case <-time.After(15 * latencyWindow):
		t.Error("nothing published in fifteen windows")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("run goes on after its context is done")
	}
	ended := make(chan struct{})
	go func() { defer close(ended); c.run(t.Context(), &fakeRing{closed: true}) }()
	select {
	case <-ended:
	case <-time.After(20 * time.Second):
		t.Fatal("run goes on after the ring is closed")
	}
}

// A ring that cannot be read is tried once a second, not as fast as it fails.
func TestLatencyRunWaitsAfterAnError(t *testing.T) {
	ring := &fakeRing{fail: 1 << 30}
	ctx, cancel := context.WithTimeout(t.Context(), 1500*time.Millisecond)
	defer cancel()
	newLatencyCollector(1, func([]byte) {}).run(ctx, ring)
	if n := ring.failed.Load(); n < 1 || n > 3 {
		t.Errorf("%d reads of a broken ring in 1.5 s", n)
	}
}

// A publisher that waits does not hold up the reading, and what is read
// meanwhile goes out with the next window (R8).
func TestLatencyASlowPublisherLosesNothing(t *testing.T) {
	read, dropped := latencyEventsRead.WithLabelValues("tcp_recv").Value(), latencyEventsDropped.WithLabelValues("tcp_recv").Value()
	release, sent := make(chan struct{}), make(chan uint64, 16)
	c := newLatencyCollector(1<<30, func(b []byte) {
		<-release
		var p publishedLatency
		if err := json.Unmarshal(b, &p); err != nil {
			t.Error(err)
		}
		sent <- p.Samples
	})
	// The clock runs fast: a window is 20 ms here.
	start := time.Now()
	c.now = func() time.Time { return start.Add(100 * time.Since(start)) }
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	ring := &fakeRing{records: [][]byte{rawLatencyEvent(1, 1, 10)}}
	ring.endless.Store(true)
	go func() {
		defer close(done)
		c.run(ctx, ring)
	}()
	grown := func(than float64) float64 {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			if v := latencyEventsRead.WithLabelValues("tcp_recv").Value() - read; v > than {
				return v
			}
			if time.Now().After(deadline) {
				t.Fatal("the reading stands still behind the publisher")
			}
		}
	}
	grown(grown(grown(0)))
	ring.endless.Store(false)
	close(release)
	// Every call read is published, the ones of the waiting windows too.
	got := uint64(0)
	for deadline := time.After(5 * time.Second); ; {
		select {
		case n := <-sent:
			got += n
			continue
		case <-time.After(300 * time.Millisecond): // 15 windows with nothing in them
		case <-deadline:
		}
		break
	}
	// On a slow machine the wait can pass maxLatencyHold of this fast clock:
	// what was given up then is counted.
	all, lost := latencyEventsRead.WithLabelValues("tcp_recv").Value()-read, latencyEventsDropped.WithLabelValues("tcp_recv").Value()-dropped
	if float64(got)+lost != all || got == 0 {
		t.Errorf("%d calls published and %v dropped of %v read", got, lost, all)
	}
	cancel()
	<-done
}

// A publisher stuck for minutes: what waited too long is dropped and counted,
// not shown as of now.
func TestLatencyAWindowDoesNotWaitForEver(t *testing.T) {
	dropped := latencyEventsDropped.WithLabelValues("tcp_accept").Value()
	c := newLatencyCollector(1<<30, func([]byte) { <-t.Context().Done() })
	start := time.Now()
	c.now = func() time.Time { return start.Add(100 * time.Since(start)) }
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ring := &fakeRing{records: [][]byte{rawLatencyEvent(3, 1, 10)}}
	ring.endless.Store(true)
	go c.run(ctx, ring)
	for deadline := time.Now().Add(10 * time.Second); latencyEventsDropped.WithLabelValues("tcp_accept").Value() == dropped; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("nothing dropped in 1,000 s of a stuck publisher")
		}
	}
	if d := 100 * time.Since(start); d < maxLatencyHold {
		t.Errorf("dropped after %s", d)
	}
}

func TestLatencyEventsPerSecFromEnv(t *testing.T) {
	if n, err := latencyEventsPerSecFromEnv(); err != nil || n != defaultLatencyEventsPerSec {
		t.Errorf("%d %v", n, err)
	}
	t.Setenv(envLatencyEventsPerSec, "500")
	if n, err := latencyEventsPerSecFromEnv(); err != nil || n != 500 {
		t.Errorf("%d %v", n, err)
	}
	for _, v := range []string{"0", "-1", "many", "99999999999"} {
		t.Setenv(envLatencyEventsPerSec, v)
		if _, err := latencyEventsPerSecFromEnv(); err == nil || !strings.Contains(err.Error(), envLatencyEventsPerSec) {
			t.Errorf("%s: %v", v, err)
		}
	}
}

func FuzzLatencyEventDecode(f *testing.F) {
	f.Add(rawLatencyEvent(1, 1, 1))
	f.Add([]byte{})
	f.Add(make([]byte, latencyEventSize+1))
	f.Fuzz(func(t *testing.T, b []byte) {
		e, err := decodeLatencyEvent(b)
		if (err == nil) != (len(b) == latencyEventSize) {
			t.Fatalf("%d bytes: %v", len(b), err)
		}
		if err == nil && e.Operation != b[40] {
			t.Fatalf("operation %d of %x", e.Operation, b)
		}
		c := newLatencyCollector(10, func([]byte) {})
		c.add(b, time.Unix(1, 0))
		c.emit(latencyWindowed{groups: c.groups})
	})
}

// The dashboard asks VictoriaMetrics for these names
// (cmd/dashboard-backend/internal/server/latency_dropped_test.go).
func TestLatencyMetricNames(t *testing.T) {
	for want, got := range map[string]string{
		"unheaded_latency_events_dropped_total":      latencyEventsDropped.Describe().Name,
		"unheaded_latency_events_read_total":         latencyEventsRead.Describe().Name,
		"unheaded_latency_operation_measured":        latencyMeasured.Describe().Name,
		"trace_collector_latency_probe_events_total": latencyStatsMetric,
	} {
		if got != want {
			t.Errorf("%s, want %s", got, want)
		}
	}
}

// An operation is measured when both its programs are attached.
func TestWhichOperationsAreMeasured(t *testing.T) {
	kl := &LatencyKprobeLoader{attached: map[string]bool{}}
	for _, ka := range kprobeAttachments {
		kl.attached[ka.progName] = true
	}
	for op, name := range latencyOperations {
		if !kl.measures(op) {
			t.Errorf("%s: both programs are attached", name)
		}
		for _, prog := range latencyPrograms[op] {
			if !kl.attached[prog] {
				t.Errorf("%s: %s is no program of the probe", name, prog)
			}
			kl.attached[prog] = false
			if kl.measures(op) {
				t.Errorf("%s without %s", name, prog)
			}
			kl.attached[prog] = true
		}
	}
	// No probe, or one whose ring cannot be read, measures nothing.
	for _, kl := range []*LatencyKprobeLoader{nil, kl} {
		for _, name := range latencyOperations {
			latencyMeasured.WithLabelValues(name).Set(1)
		}
		if err := readLatencyEvents(t.Context(), kl, 1, nil); err == nil {
			t.Error("no error")
		}
		for _, name := range latencyOperations {
			if v := latencyMeasured.WithLabelValues(name).Value(); v != 0 {
				t.Errorf("%s measured: %v", name, v)
			}
		}
	}
}
