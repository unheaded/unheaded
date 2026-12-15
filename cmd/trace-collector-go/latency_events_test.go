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
}

func collect(t *testing.T, perSec int) (*latencyCollector, func() []publishedLatency) {
	t.Helper()
	var raw [][]byte
	c := newLatencyCollector(perSec, func(b []byte) { raw = append(raw, b) })
	c.now = func() time.Time { return time.Unix(1_800_000_000, 5) }
	return c, func() []publishedLatency {
		t.Helper()
		c.flush()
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
		c.add(rawLatencyEvent(uint8(op), 42, ns))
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
		c.add(rawLatencyEvent(1, 1, ns))
	}
	c.add(rawLatencyEvent(1, 2, 50))
	got := flush()
	if len(got) != 2 || got[0].Samples != 4 || got[0].Lowest != 100 || got[0].Most != 900 || got[0].Latest != 300 || got[1].Samples != 1 || got[1].Lowest != 50 {
		t.Errorf("%+v", got)
	}
}

func TestLatencyRefusesWhatIsNoEvent(t *testing.T) {
	c, flush := collect(t, 1000)
	size, op := latencyEventsRefused.WithLabelValues("size").Value(), latencyEventsRefused.WithLabelValues("operation").Value()
	full := rawLatencyEvent(0, 1, 1)
	c.add(nil)
	c.add(full[:47])
	c.add(append(full, 0))
	c.add(rawLatencyEvent(4, 1, 1))
	c.add(rawLatencyEvent(255, 1, 1))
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
		c.add(rawLatencyEvent(1, 1, 1))
	}
	at = at.Add(time.Second)
	for range 5 {
		c.add(rawLatencyEvent(1, 1, 1))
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
		c.add(rawLatencyEvent(0, uint32(i), 1))
	}
	c.add(rawLatencyEvent(0, 5, 9)) // a group that is there goes on
	if got := flush(); len(got) != maxLatencyGroups {
		t.Errorf("%d groups, want %d", len(got), maxLatencyGroups)
	}
	if d := latencyEventsDropped.WithLabelValues("tcp_send").Value() - dropped; d != 100 {
		t.Errorf("dropped %v, want 100", d)
	}
}

// fakeRing hands out its records, then waits out each deadline as a ring
// with nothing on it does.
type fakeRing struct {
	records  [][]byte
	deadline time.Time
	fail     int
	closed   bool
}

func (r *fakeRing) SetDeadline(t time.Time) { r.deadline = t }
func (r *fakeRing) ReadInto(rec *ringbuf.Record) error {
	if r.fail > 0 {
		r.fail--
		return errors.New("interrupted")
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
	if time.Now().Before(r.deadline) {
		return os.ErrDeadlineExceeded
	}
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
	case <-time.After(3 * latencyWindow):
		t.Error("nothing published in three windows")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("run goes on after its context is done")
	}
	ended := make(chan struct{})
	go func() { defer close(ended); c.run(t.Context(), &fakeRing{closed: true}) }()
	select {
	case <-ended:
	case <-time.After(3 * time.Second):
		t.Fatal("run goes on after the ring is closed")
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
		newLatencyCollector(10, func([]byte) {}).add(b)
	})
}
