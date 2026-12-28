// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	wotanClient "unheaded/pkg/wotan-client"
)

// ── TracePublisher creation tests ─────────────────────────────────────────

func TestNewTracePublisher(t *testing.T) {
	config := DefaultTracePublisherConfig()
	pub := NewTracePublisher(config)

	if pub == nil {
		t.Fatal("NewTracePublisher returned nil")
	}
	if pub.IsConnected() {
		t.Error("new publisher should not be connected")
	}
}

func TestDefaultTracePublisherConfig(t *testing.T) {
	config := DefaultTracePublisherConfig()

	if config.WotanAddr != "localhost:18001" {
		t.Errorf("WotanAddr = %q, want \"localhost:18001\"", config.WotanAddr)
	}
	if config.WotanHTTPAddr != "localhost:18000" {
		t.Errorf("WotanHTTPAddr = %q, want \"localhost:18000\"", config.WotanHTTPAddr)
	}
	if config.BatchSize != 100 {
		t.Errorf("BatchSize = %d, want 100", config.BatchSize)
	}
	if config.FlushInterval != 50*time.Millisecond {
		t.Errorf("FlushInterval = %v, want 50ms", config.FlushInterval)
	}
}

// ── PublishPacketEvent tests ──────────────────────────────────────────────

func TestTracePublisher_PublishPacketEvent(t *testing.T) {
	config := DefaultTracePublisherConfig()
	config.BatchSize = 1000 // Large batch to prevent auto-flush
	pub := NewTracePublisher(config)

	te := makeTraceEntry(
		net.ParseIP("10.0.0.1"),
		net.ParseIP("10.0.0.2"),
		8080, 443, 6, uint64(time.Now().UnixNano()),
	)

	err := pub.PublishPacketEvent(te)
	if err != nil {
		t.Fatalf("PublishPacketEvent: %v", err)
	}

	stats := pub.Stats()
	if stats.PacketEvents != 1 {
		t.Errorf("PacketEvents = %d, want 1", stats.PacketEvents)
	}
}

func TestTracePublisher_PublishMultiplePacketEvents(t *testing.T) {
	config := DefaultTracePublisherConfig()
	config.BatchSize = 1000
	pub := NewTracePublisher(config)

	for i := 0; i < 10; i++ {
		te := makeTraceEntry(
			net.ParseIP("10.0.0.1"),
			net.ParseIP("10.0.0.2"),
			uint16(8080+i), 443, 6, uint64(i*1000),
		)
		if err := pub.PublishPacketEvent(te); err != nil {
			t.Fatalf("PublishPacketEvent[%d]: %v", i, err)
		}
	}

	stats := pub.Stats()
	if stats.PacketEvents != 10 {
		t.Errorf("PacketEvents = %d, want 10", stats.PacketEvents)
	}
}

// ── PublishFlowEvent tests ───────────────────────────────────────────────

func TestTracePublisher_PublishFlowEvent(t *testing.T) {
	config := DefaultTracePublisherConfig()
	config.BatchSize = 1000
	pub := NewTracePublisher(config)

	payload, _ := json.Marshal(map[string]string{"type": "flow", "action": "new"})
	pub.PublishFlowEvent(payload)

	stats := pub.Stats()
	if stats.FlowEvents != 1 {
		t.Errorf("FlowEvents = %d, want 1", stats.FlowEvents)
	}
}

// ── PublishLatencyEvent tests ────────────────────────────────────────────

func TestTracePublisher_PublishLatencyEvent(t *testing.T) {
	config := DefaultTracePublisherConfig()
	config.BatchSize = 1000
	pub := NewTracePublisher(config)

	payload, _ := json.Marshal(map[string]interface{}{"rtt_ns": 5000000})
	pub.PublishLatencyEvent(payload)

	stats := pub.Stats()
	if stats.LatencyEvents != 1 {
		t.Errorf("LatencyEvents = %d, want 1", stats.LatencyEvents)
	}
}

// ── PublishCorrelatedFlow tests ──────────────────────────────────────────

func TestTracePublisher_PublishCorrelatedFlow(t *testing.T) {
	config := DefaultTracePublisherConfig()
	config.BatchSize = 1000
	pub := NewTracePublisher(config)

	flow := &CorrelatedFlow{
		Forward: &TrackedFlow{
			PacketCount: 5,
			ByteCount:   640,
		},
		Reverse: &TrackedFlow{
			PacketCount: 3,
			ByteCount:   384,
		},
		RTTNS:   5000000,
		Matched: true,
	}

	err := pub.PublishCorrelatedFlow(flow)
	if err != nil {
		t.Fatalf("PublishCorrelatedFlow: %v", err)
	}

	stats := pub.Stats()
	if stats.CorrelatedSent != 1 {
		t.Errorf("CorrelatedSent = %d, want 1", stats.CorrelatedSent)
	}
}

// ── Flush tests ─────────────────────────────────────────────────────────

func TestTracePublisher_Flush(t *testing.T) {
	config := DefaultTracePublisherConfig()
	config.BatchSize = 1000
	pub := NewTracePublisher(config)
	pub.wc = &flakyWotan{} // takes every batch

	// Enqueue some events
	for i := 0; i < 5; i++ {
		te := makeTraceEntry(
			net.ParseIP("10.0.0.1"),
			net.ParseIP("10.0.0.2"),
			uint16(8080+i), 443, 6, uint64(i*1000),
		)
		pub.PublishPacketEvent(te)
	}

	// Flush manually.
	// One topic per event (ADR-147 Phase 10): 5 packet events → one batch on traces.packet.
	pub.Flush(context.Background())

	stats := pub.Stats()
	if stats.BatchesSent != 1 {
		t.Errorf("BatchesSent = %d, want 1 (traces.packet only)", stats.BatchesSent)
	}
	if stats.EventsSent != 5 {
		t.Errorf("EventsSent = %d, want 5 (5 events, one topic)", stats.EventsSent)
	}
	if stats.FlushCycles != 1 {
		t.Errorf("FlushCycles = %d, want 1", stats.FlushCycles)
	}
}

func TestTracePublisher_AutoFlushOnBatchSize(t *testing.T) {
	config := DefaultTracePublisherConfig()
	config.BatchSize = 3 // Small batch for auto-flush testing
	pub := NewTracePublisher(config)
	pub.wc = &flakyWotan{} // takes every batch

	// Enqueue exactly BatchSize events to trigger auto-flush
	for i := 0; i < 3; i++ {
		te := makeTraceEntry(
			net.ParseIP("10.0.0.1"),
			net.ParseIP("10.0.0.2"),
			uint16(8080+i), 443, 6, uint64(i*1000),
		)
		pub.PublishPacketEvent(te)
	}

	stats := pub.Stats()
	// The batch should have been flushed automatically
	if stats.BatchesSent < 1 {
		t.Errorf("BatchesSent = %d, want >= 1 (auto-flush)", stats.BatchesSent)
	}
}

func TestTracePublisher_FlushEmpty(t *testing.T) {
	config := DefaultTracePublisherConfig()
	pub := NewTracePublisher(config)

	// Flush with nothing enqueued
	pub.Flush(context.Background())

	stats := pub.Stats()
	if stats.BatchesSent != 0 {
		t.Errorf("BatchesSent = %d, want 0 (nothing to flush)", stats.BatchesSent)
	}
	if stats.FlushCycles != 1 {
		t.Errorf("FlushCycles = %d, want 1", stats.FlushCycles)
	}
}

// ── Multi-topic batching tests ───────────────────────────────────────────

func TestTracePublisher_MultiTopicFlush(t *testing.T) {
	config := DefaultTracePublisherConfig()
	config.BatchSize = 1000
	pub := NewTracePublisher(config)
	pub.wc = &flakyWotan{} // takes every batch

	// Publish to different topics
	te := makeTraceEntry(
		net.ParseIP("10.0.0.1"),
		net.ParseIP("10.0.0.2"),
		8080, 443, 6, 1000,
	)
	pub.PublishPacketEvent(te)

	flowPayload, _ := json.Marshal(map[string]string{"type": "flow"})
	pub.PublishFlowEvent(flowPayload)

	latencyPayload, _ := json.Marshal(map[string]interface{}{"rtt_ns": 1000})
	pub.PublishLatencyEvent(latencyPayload)

	// Flush all: one batch per event type, on traces.* only.
	pub.Flush(context.Background())

	stats := pub.Stats()
	if stats.BatchesSent != 3 {
		t.Errorf("BatchesSent = %d, want 3 (one per event type, traces.* only)", stats.BatchesSent)
	}
	if stats.EventsSent != 3 {
		t.Errorf("EventsSent = %d, want 3", stats.EventsSent)
	}
}

// ── Connected state tests ────────────────────────────────────────────────

func TestTracePublisher_NotConnectedWithoutConnect(t *testing.T) {
	config := DefaultTracePublisherConfig()
	pub := NewTracePublisher(config)

	if pub.IsConnected() {
		t.Error("should not be connected without calling Connect()")
	}

	// Without a client a flush drops the events
	te := makeTraceEntry(
		net.ParseIP("10.0.0.1"),
		net.ParseIP("10.0.0.2"),
		8080, 443, 6, 1000,
	)
	pub.PublishPacketEvent(te)
	pub.Flush(context.Background())

	// Still not "connected" — there is no client
	if pub.IsConnected() {
		t.Error("should not be connected after flush without Connect()")
	}
}

// ── TracePublisher.Run tests ─────────────────────────────────────────────

// ctxWotan takes a batch only while its context lives, as a real client does.
type ctxWotan struct{ sent chan string }

func (w *ctxWotan) PublishPreferGRPC(ctx context.Context, topic, _ string, _ []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	w.sent <- topic
	return nil
}

func TestTracePublisher_RunFlushesOnItsTimer(t *testing.T) {
	config := DefaultTracePublisherConfig()
	config.FlushInterval = 10 * time.Millisecond
	config.BatchSize = 1000
	pub, wc := NewTracePublisher(config), &ctxWotan{sent: make(chan string, 4)}
	pub.wc = wc
	go pub.Run(t.Context())
	pub.PublishFlowEvent(json.RawMessage(`{}`))
	select {
	case topic := <-wc.sent:
		if topic != TopicTracesFlow {
			t.Errorf("sent on %s", topic)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("a queued event was never flushed")
	}
}

// What is still queued at a shutdown goes out, though the run's own context
// is done by then.
func TestTracePublisher_RunFlushesAtShutdown(t *testing.T) {
	config := DefaultTracePublisherConfig()
	config.FlushInterval = time.Hour
	config.BatchSize = 1000
	pub, wc := NewTracePublisher(config), &ctxWotan{sent: make(chan string, 4)}
	pub.wc = wc
	pub.PublishFlowEvent(json.RawMessage(`{}`))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	pub.Run(ctx)
	if s := pub.Stats(); s.EventsSent != 1 || s.Errors != 0 {
		t.Errorf("after the shutdown: %+v, want the queued event sent", s)
	}
}

// ── Topic constant tests ────────────────────────────────────────────────

func TestTopicConstants(t *testing.T) {
	if TopicTracesPacket != "traces.packet" {
		t.Errorf("TopicTracesPacket = %q", TopicTracesPacket)
	}
	if TopicTracesFlow != "traces.flow" {
		t.Errorf("TopicTracesFlow = %q", TopicTracesFlow)
	}
	if TopicTracesLatency != "traces.latency" {
		t.Errorf("TopicTracesLatency = %q", TopicTracesLatency)
	}
	if TopicTracesCorrelated != "traces.correlated" {
		t.Errorf("TopicTracesCorrelated = %q", TopicTracesCorrelated)
	}
	if TopicTracesStats != "traces.stats" {
		t.Errorf("TopicTracesStats = %q", TopicTracesStats)
	}
}

// A FLOW_STATS snapshot is queued on traces.stats and nowhere else.
func TestTracePublisher_PublishStats(t *testing.T) {
	config := DefaultTracePublisherConfig()
	config.BatchSize = 1000
	pub := NewTracePublisher(config)

	pub.PublishStats(json.RawMessage(`{"packets_ingress":1}`))

	pub.mu.Lock()
	defer pub.mu.Unlock()
	if got := len(pub.batches[TopicTracesStats]); got != 1 {
		t.Errorf("traces.stats batch = %d messages, want 1", got)
	}
	if len(pub.batches) != 1 {
		t.Errorf("queued on %d topics, want only traces.stats", len(pub.batches))
	}
}

// A stats snapshot is published on traces.stats through the process's
// client, which joins the topic on first publish (ADR-147 Phase 7: Connect
// no longer builds a client of its own).
func TestTracePublisher_StatsJoinsStatsTopic(t *testing.T) {
	srv := newTestWotanHTTPServer(t)
	defer srv.Close()

	wc := testWotan(t, strings.TrimPrefix(srv.URL, "http://"))
	pub := NewTracePublisher(DefaultTracePublisherConfig())
	if err := pub.Connect(wc); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	pub.PublishStats(json.RawMessage(`{"packets_ingress":1}`))
	pub.Flush(context.Background())
	if _, ok := wc.GetSubscriber(TopicTracesStats); !ok {
		t.Errorf("publishing stats did not join %s", TopicTracesStats)
	}
}

// Connect refuses a missing client: batches are dropped, not panicked on.
func TestTracePublisher_ConnectNilClient(t *testing.T) {
	pub := NewTracePublisher(DefaultTracePublisherConfig())
	if err := pub.Connect(nil); err == nil {
		t.Fatal("Connect(nil) returned no error")
	}
	var none *wotanClient.Client
	if err := pub.Connect(none); err == nil {
		t.Fatal("Connect of a nil *Client returned no error")
	}
	if pub.IsConnected() {
		t.Error("connected without a client")
	}
}

// ── HTTP fallback tests ─────────────────────────────────────────────────
// These tests verify the HTTP REST fallback path works when gRPC is unavailable.
// Wotan is gRPC-first, but HTTP fallback ensures resilience.

// newTestWotanHTTPServer creates a mock Wotan HTTP server that handles
// subscribe and publish endpoints.
func newTestWotanHTTPServer(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/subscribe") && r.Method == http.MethodPost:
			// Mock subscribe: return 201 Created with approved subscriber
			topic := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/topics/"), "/subscribe")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(map[string]interface{}{
				"subscriber": map[string]interface{}{
					"subscriber_id": "test-sub-001",
					"topic":         topic,
					"display_name":  "test",
					"status":        "approved",
					"requested_at":  time.Now().Format(time.RFC3339),
				},
			})
		case strings.HasSuffix(r.URL.Path, "/publish") && r.Method == http.MethodPost:
			// Mock publish: accept message
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(map[string]interface{}{
				"message_id": "msg-001",
				"seq":        1,
				"timestamp":  time.Now().Format(time.RFC3339),
			})
		case strings.HasSuffix(r.URL.Path, "/messages") && r.Method == http.MethodGet:
			// Mock get messages
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			json.NewEncoder(w).Encode(map[string]interface{}{
				"messages": []interface{}{},
			})
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
}

// gRPC refused: the process's client publishes over HTTP, and the batch
// arrives there whole.
func TestTracePublisher_FlushViaHTTPFallback(t *testing.T) {
	f := &fakeWotan{subscriberID: "6f1c2d3e-0000-4000-8000-000000000003", payloads: map[string][]string{}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	wc, err := wotanClient.NewClientWithGRPC(strings.TrimPrefix(srv.URL, "http://"), "127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	defer wc.Close()

	config := DefaultTracePublisherConfig()
	config.BatchSize = 1000
	pub := NewTracePublisher(config)
	if err := pub.Connect(wc); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if !pub.IsConnected() {
		t.Error("not connected after Connect()")
	}
	for i := range 5 {
		te := makeTraceEntry(net.ParseIP("10.0.0.1"), net.ParseIP("10.0.0.2"), uint16(8080+i), 443, 6, uint64(i*1000))
		if err := pub.PublishPacketEvent(te); err != nil {
			t.Fatal(err)
		}
	}
	pub.Flush(context.Background())

	if s := pub.Stats(); s.BatchesSent != 1 || s.EventsSent != 5 || s.Errors != 0 {
		t.Errorf("stats %+v, want one batch of 5 sent and no error", s)
	}
	got := f.payloads[TopicTracesPacket]
	var batch []json.RawMessage
	if len(got) != 1 || json.Unmarshal([]byte(got[0]), &batch) != nil || len(batch) != 5 {
		t.Errorf("%s got %q, want one batch of 5", TopicTracesPacket, got)
	}
}

// TestFlush_LogsOncePerOutage: a run of failed batches on a topic logs the
// first failure only (until the 1000th); a success ends the run and logs
// the recovery with the count. Each failure was one log line before, which
// wrote 4.3 GB while Wotan was down for ten hours.
func TestFlush_LogsOncePerOutage(t *testing.T) {
	var buf strings.Builder
	prev := log.Logger
	log.Logger = zerolog.New(&buf)
	defer func() { log.Logger = prev }()

	// Nothing listens here: every publish fails (gRPC refused, then HTTP
	// refused).
	wc, err := wotanClient.NewClientWithGRPC("127.0.0.1:1", "127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	defer wc.Close()
	pub := NewTracePublisher(DefaultTracePublisherConfig())
	pub.wc = wc

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for i := 0; i < 5; i++ {
		pub.PublishFlowEvent(json.RawMessage(`{"n":1}`))
		pub.Flush(ctx)
	}
	if got := strings.Count(buf.String(), "failed to publish batch"); got != 1 {
		t.Fatalf("5 failed batches on traces.flow logged %d times, want 1 (once per outage):\n%s", got, buf.String())
	}
	if got := pub.Stats().Errors; got != 5 {
		t.Errorf("Stats().Errors = %d, want 5 (every failure still counted)", got)
	}
	if n := pub.noteSuccess(TopicTracesFlow); n != 5 {
		t.Errorf("failure run = %d, want 5", n)
	}
	if n := pub.noteFailure(TopicTracesFlow); n != 1 {
		t.Errorf("after recovery the next failure starts a new run at %d, want 1", n)
	}
}

// TestPublishRaw_LogsOncePerOutage: the readers' best-effort publishes
// (flow, latency, trace, stats) logged every failure; with Wotan down that
// was 755k "flow publish failed" lines in west's syslog in four days
// (2026-10-18..22).
func TestPublishRaw_LogsOncePerOutage(t *testing.T) {
	var buf strings.Builder
	prev := log.Logger
	log.Logger = zerolog.New(&buf)
	defer func() { log.Logger = prev }()

	wc, err := wotanClient.NewClientWithGRPC("127.0.0.1:1", "127.0.0.1:1") // nothing listens
	if err != nil {
		t.Fatal(err)
	}
	defer wc.Close()
	wp := NewWotanPublisher(wc, 100, time.Second)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for i := 0; i < 5; i++ {
		if err := wp.PublishRaw(ctx, "traces.flow", []byte(`{"n":1}`)); err == nil {
			t.Fatal("publish to a dead Wotan succeeded")
		}
	}
	if got := strings.Count(buf.String(), "best-effort publish failed"); got != 1 {
		t.Fatalf("5 failed publishes logged %d times, want 1:\n%s", got, buf.String())
	}
	wp.notePublish("traces.flow", nil)
	if !strings.Contains(buf.String(), "best-effort publishing recovered") {
		t.Errorf("recovery not logged:\n%s", buf.String())
	}
	buf.Reset()
	wp.notePublish("traces.flow", errors.New("down again"))
	if got := strings.Count(buf.String(), "best-effort publish failed"); got != 1 {
		t.Errorf("first failure after recovery logged %d times, want 1", got)
	}
}

// deafWotan answers nothing until the caller gives up, or after its delay.
type deafWotan struct {
	after time.Duration
	left  chan time.Duration // how long each caller was ready to wait
}

func (d *deafWotan) PublishPreferGRPC(ctx context.Context, _, _ string, _ []byte) error {
	deadline, ok := ctx.Deadline()
	if !ok {
		d.left <- -1
		return errors.New("a wait without end")
	}
	d.left <- time.Until(deadline)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d.after):
		return nil
	}
}

// The last flush has a limit, all topics together.
func TestTracePublisher_TheLastFlushHasALimit(t *testing.T) {
	wc := &deafWotan{left: make(chan time.Duration, 4)}
	pub := NewTracePublisher(DefaultTracePublisherConfig())
	pub.wc = wc
	pub.PublishFlowEvent(json.RawMessage(`{}`))
	pub.PublishLatencyEvent(json.RawMessage(`{}`))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	pub.Run(ctx)
	for range 2 {
		if left := <-wc.left; left <= 0 || left > lastFlush {
			t.Errorf("the last flush may take %s, want at most %s", left, lastFlush)
		}
	}
	if lastFlush != 5*time.Second {
		t.Errorf("lastFlush = %s, want 5s", lastFlush)
	}
}

// The unified mode does not return before that flush: main ends the process.
func TestPublishAndServeWaitsForTheLastFlush(t *testing.T) {
	pub := NewTracePublisher(DefaultTracePublisherConfig())
	pub.wc = &deafWotan{after: 100 * time.Millisecond, left: make(chan time.Duration, 4)}
	pub.PublishFlowEvent(json.RawMessage(`{}`))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	publishAndServe(ctx, pub, &http.Server{ReadHeaderTimeout: time.Second}, listeners{stop: func(error) {}})
	if s := pub.Stats(); s.EventsSent != 1 {
		t.Errorf("returned with %d events sent, want the one that was queued", s.EventsSent)
	}
}
