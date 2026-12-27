// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/auth"
	"unheaded/pkg/ebpf"
	"unheaded/pkg/metrics/prom"
	"unheaded/pkg/transport"
)

// Calls closer together than one token used to move the fill mark and add
// nothing, so a flow of events above the limit was dropped whole.
func TestRateLimiter_RefillsUnderASteadyFlood(t *testing.T) {
	rl := NewRateLimiter(100)
	for rl.Allow() {
	}
	allowed := 0
	for i := 0; i < 1000; i++ { // one event every 1 ms, on a clock moved by hand
		rl.lastFill -= int64(time.Millisecond)
		if rl.Allow() {
			allowed++
		}
	}
	if allowed < 90 {
		t.Errorf("%d events passed in a second at 100 a second", allowed)
	}
}

func TestRateLimiter_ALongQuietDoesNotOverflow(t *testing.T) {
	rl := NewRateLimiter(10000)
	rl.lastFill -= int64(20 * 24 * time.Hour)
	if !rl.Allow() {
		t.Error("the first event after 20 quiet days was dropped")
	}
}

func TestRateLimiter_AClockSetBack(t *testing.T) {
	rl := NewRateLimiter(10)
	for rl.Allow() {
	}
	rl.lastFill += int64(time.Hour)
	if !rl.Allow() {
		t.Error("no event passes until the clock has caught up")
	}
}

// New flows beyond the table's bound are counted, not kept: their addresses
// come from the network.
func TestPacketCorrelator_TheTableIsBounded(t *testing.T) {
	cfg := DefaultPacketCorrelatorConfig()
	cfg.MaxFlows = 10
	pc := NewPacketCorrelator(cfg)
	before := correlatorDropped.WithLabelValues("table").Value()
	for i := range 50 {
		pc.Add(&TraceEntry{SrcIP: [16]byte{15: byte(i)}, DstIP: [16]byte{15: 200}, SrcPort: 1000, DstPort: 80, Protocol: 6, TimestampNS: 1})
	}
	if n := pc.Len(); n != 10 {
		t.Errorf("%d flows kept, bound 10", n)
	}
	if n := correlatorDropped.WithLabelValues("table").Value() - before; n != 40 {
		t.Errorf("%v counted as not tracked, want 40", n)
	}
}

func TestTraceReader_CountsWhatAFullQueueDrops(t *testing.T) {
	r := NewTraceReader(TraceReaderConfig{BatchSize: 1}) // a queue of four
	ch := make(chan []byte, 10)
	for range 10 {
		ch <- encodeKernelPacketEvent(net.ParseIP("10.0.0.1"), net.ParseIP("10.0.0.2"), 1, 2, 6, 100)
	}
	close(ch)
	before := readerErrors.WithLabelValues("dropped").Value()
	_ = r.Run(context.Background(), ch) // ends on the closed channel
	if n := readerErrors.WithLabelValues("dropped").Value() - before; n != 6 {
		t.Errorf("%v dropped events counted, want 6", n)
	}
}

// Without a client every batch is dropped; it used to count as sent.
func TestTracePublisher_WithoutAClientNothingIsSent(t *testing.T) {
	tp := NewTracePublisher(DefaultTracePublisherConfig())
	tp.PublishFlowEvent(json.RawMessage(`{}`))
	tp.Flush(context.Background())
	if s := tp.Stats(); s.EventsSent != 0 || s.BatchesSent != 0 || s.Errors != 1 {
		t.Errorf("stats %+v, want nothing sent and one error", s)
	}
}

// A collector whose loader cannot open used to run on a mock and report the
// programs loaded and attached.
func TestUnifiedMode_NoLoaderIsAnError(t *testing.T) {
	old, oldPM, oldLat := newBPFLoader, *enablePacketMarker, *enableLatencyProbe
	t.Cleanup(func() { newBPFLoader, *enablePacketMarker, *enableLatencyProbe = old, oldPM, oldLat })
	*enablePacketMarker, *enableLatencyProbe = false, false
	refused := errors.New("no bpf here")
	newBPFLoader = func(context.Context, NativeBPFLoaderConfig) (BPFLoader, error) { return nil, refused }
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	err := runUnifiedMode(ctx, transport.NewHealthServer("t"), transport.DefaultConfig(), nil, auth.ServiceAuthConfig{}, listeners{stop: func(error) {}})
	if !errors.Is(err, refused) {
		t.Errorf("err = %v, want the loader's", err)
	}
}

func TestZeroProgramsLoaded(t *testing.T) {
	zeroProgramsLoaded([]ProgramStatus{{Name: "sweep_on", Enabled: true}, {Name: "sweep_off"}})
	w := httptest.NewRecorder()
	prom.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	if !strings.Contains(w.Body.String(), `trace_collector_programs_loaded{program="sweep_on"} 0`) {
		t.Error("an enabled program that is not loaded has no series at 0")
	}
	if strings.Contains(w.Body.String(), "sweep_off") {
		t.Error("a program that is off has a series")
	}
}

func TestStreamEnded(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	if streamEnded(ctx, "ring") == nil {
		t.Error("a stream that ends by itself is a failure")
	}
	cancel()
	if err := streamEnded(ctx, "ring"); err != nil {
		t.Errorf("after a shutdown: %v", err)
	}
}

type flakyWotan struct{ err error }

func (f *flakyWotan) PublishPreferGRPC(context.Context, string, string, []byte) error { return f.err }

func TestPublishAnamnesis_HealthRecovers(t *testing.T) {
	w := &flakyWotan{err: errors.New("down")}
	wp, hs := NewWotanPublisher(w, 1, time.Second), transport.NewHealthServer("t")
	evs := []*ebpf.AnamnesisEvent{{}}
	publishAnamnesis(context.Background(), wp, hs, "t", evs)
	if hs.Status() == transport.StatusHealthy {
		t.Error("healthy after a failed publish")
	}
	w.err = nil
	publishAnamnesis(context.Background(), wp, hs, "t", evs)
	if hs.Status() != transport.StatusHealthy {
		t.Error("still degraded after a publish that worked")
	}
}

// The batches still held at a shutdown go out, though the run's context is done.
func TestFlushAnamnesisAtShutdown(t *testing.T) {
	wc := &ctxWotan{sent: make(chan string, 4)}
	wp, hs := NewWotanPublisher(wc, 1, time.Second), transport.NewHealthServer("t")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	batches := map[string][]*ebpf.AnamnesisEvent{"a": {{}}, "b": {{}}}
	flushAnamnesis(ctx, wp, hs, batches)
	if len(wc.sent) != 2 || len(batches) != 0 {
		t.Errorf("%d batches sent, %d left; want 2 and none", len(wc.sent), len(batches))
	}
}
