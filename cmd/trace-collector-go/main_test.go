// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package main

import (
	"context"
	"encoding/json"
	"flag"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/ebpf"
)

// ── FlowCorrelator tests ───────────────────────────────────────────────────

func makeEvent(evType ebpf.EventType, hopID uint8, flowLabel uint16, ts uint64) *ebpf.AnamnesisEvent {
	return &ebpf.AnamnesisEvent{
		TimestampNs: ts,
		EventType:   evType,
		HopID:       hopID,
		FlowLabelLo: flowLabel,
		Monad: ebpf.MonadState{
			Version:      ebpf.MonadVersion,
			SrcServiceID: 0x0A,
			DstServiceID: 0x0B,
			HopCount:     hopID,
			FlowAction:   0x01,
			CircuitState: 0x01,
		},
	}
}

func TestFlowCorrelator_CompleteFlow(t *testing.T) {
	fc := NewFlowCorrelator(60 * time.Second)

	// Send BIRTH → HOP → HOP → DEATH for flow 0x1234
	fc.Add(makeEvent(ebpf.EventBirth, 0, 0x1234, 1000))
	fc.Add(makeEvent(ebpf.EventHop, 1, 0x1234, 2000))
	fc.Add(makeEvent(ebpf.EventHop, 2, 0x1234, 3000))
	fc.Add(makeEvent(ebpf.EventDeath, 3, 0x1234, 4000))

	// Should get a completed flow
	select {
	case flow := <-fc.CompletedFlows():
		if flow.FlowLabel != 0x1234 {
			t.Errorf("FlowLabel = 0x%04x, want 0x1234", flow.FlowLabel)
		}
		if flow.HopCount != 2 {
			t.Errorf("HopCount = %d, want 2", flow.HopCount)
		}
		if !flow.Complete {
			t.Error("expected Complete = true")
		}
		if flow.Birth == nil {
			t.Error("expected Birth event")
		}
		if flow.Death == nil {
			t.Error("expected Death event")
		}
		if flow.StartNs != 1000 {
			t.Errorf("StartNs = %d, want 1000", flow.StartNs)
		}
		if flow.EndNs != 4000 {
			t.Errorf("EndNs = %d, want 4000", flow.EndNs)
		}
	case <-time.After(time.Second):
		t.Fatal("timeout waiting for completed flow")
	}

	// No in-flight flows
	if fc.Len() != 0 {
		t.Errorf("Len() = %d, want 0", fc.Len())
	}
}

func TestFlowCorrelator_IncompleteFlow(t *testing.T) {
	fc := NewFlowCorrelator(60 * time.Second)

	// Only BIRTH and HOP — no DEATH
	fc.Add(makeEvent(ebpf.EventBirth, 0, 0x5678, 1000))
	fc.Add(makeEvent(ebpf.EventHop, 1, 0x5678, 2000))

	// No completed flow should be emitted
	select {
	case <-fc.CompletedFlows():
		t.Fatal("should not emit incomplete flow")
	case <-time.After(50 * time.Millisecond):
		// Expected
	}

	// One in-flight flow
	if fc.Len() != 1 {
		t.Errorf("Len() = %d, want 1", fc.Len())
	}
}

func TestFlowCorrelator_MultipleFlows(t *testing.T) {
	fc := NewFlowCorrelator(60 * time.Second)

	// Two concurrent flows
	fc.Add(makeEvent(ebpf.EventBirth, 0, 0x0001, 1000))
	fc.Add(makeEvent(ebpf.EventBirth, 0, 0x0002, 1100))
	fc.Add(makeEvent(ebpf.EventHop, 1, 0x0001, 2000))
	fc.Add(makeEvent(ebpf.EventDeath, 2, 0x0002, 2100)) // flow 2 completes first
	fc.Add(makeEvent(ebpf.EventDeath, 2, 0x0001, 3000)) // flow 1 completes second

	// Read both completed flows
	flows := make(map[uint16]*FlowRecord)
	for i := 0; i < 2; i++ {
		select {
		case flow := <-fc.CompletedFlows():
			flows[flow.FlowLabel] = flow
		case <-time.After(time.Second):
			t.Fatalf("timeout waiting for flow %d", i)
		}
	}

	if _, ok := flows[0x0001]; !ok {
		t.Error("missing flow 0x0001")
	}
	if _, ok := flows[0x0002]; !ok {
		t.Error("missing flow 0x0002")
	}
}

func TestFlowCorrelator_GC(t *testing.T) {
	fc := NewFlowCorrelator(100 * time.Millisecond)

	// Add stale flow
	fc.Add(makeEvent(ebpf.EventBirth, 0, 0x9999, 1000))

	if removed := fc.GC(1000 + uint64(50*time.Millisecond)); removed != 0 || fc.Len() != 1 {
		t.Fatalf("GC removed %d before the TTL, %d left; want 0 and 1", removed, fc.Len())
	}

	// GC with "now" far in the future
	removed := fc.GC(1000 + uint64(time.Second.Nanoseconds()))
	if removed != 1 {
		t.Errorf("GC removed = %d, want 1", removed)
	}
	if fc.Len() != 0 {
		t.Errorf("Len() = %d after GC, want 0", fc.Len())
	}
}

func TestFlowCorrelator_AnomalyEvents(t *testing.T) {
	fc := NewFlowCorrelator(60 * time.Second)

	fc.Add(makeEvent(ebpf.EventBirth, 0, 0xAAAA, 1000))
	fc.Add(makeEvent(ebpf.EventAnomaly, 1, 0xAAAA, 1500))
	fc.Add(makeEvent(ebpf.EventChaos, 1, 0xAAAA, 1700))
	fc.Add(makeEvent(ebpf.EventDeath, 2, 0xAAAA, 2000))

	select {
	case flow := <-fc.CompletedFlows():
		if len(flow.Anomalies) != 2 {
			t.Errorf("Anomalies count = %d, want 2", len(flow.Anomalies))
		}
	case <-time.After(time.Second):
		t.Fatal("timeout")
	}
}

// ── RateLimiter tests ───────────────────────────────────────────────────────

func TestRateLimiter_Unlimited(t *testing.T) {
	rl := NewRateLimiter(0)
	for i := 0; i < 100; i++ {
		if !rl.Allow() {
			t.Fatalf("unlimited rate limiter rejected event %d", i)
		}
	}
}

func TestRateLimiter_DropsExcess(t *testing.T) {
	rl := NewRateLimiter(10) // 10/sec

	start, allowed := time.Now(), 0
	for i := 0; i < 100; i++ {
		if rl.Allow() {
			allowed++
		}
	}

	most := 10 + int(10*time.Since(start).Seconds()) + 1 // what was refilled meanwhile
	if allowed < 10 || allowed > most {
		t.Errorf("allowed %d events, want 10 to %d", allowed, most)
	}
	if got := int(rl.Dropped()); got != 100-allowed {
		t.Errorf("Dropped() = %d with %d of 100 allowed", got, allowed)
	}
}

// ── Topic mapping tests ─────────────────────────────────────────────────────

func TestTopicForEvent(t *testing.T) {
	tests := []struct {
		et   ebpf.EventType
		want string
	}{
		{ebpf.EventBirth, TopicBirth},
		{ebpf.EventHop, TopicHop},
		{ebpf.EventDeath, TopicDeath},
		{ebpf.EventAnomaly, TopicAnomaly},
		{ebpf.EventChaos, TopicChaos},
	}
	for _, tt := range tests {
		if got := topicForEvent(tt.et); got != tt.want {
			t.Errorf("topicForEvent(%v) = %q, want %q", tt.et, got, tt.want)
		}
	}
}

// ── TransformEvent tests ────────────────────────────────────────────────────

func TestTransformEvent(t *testing.T) {
	ev := makeEvent(ebpf.EventBirth, 1, 0x1234, 1000)

	data, err := TransformEvent(ev)
	if err != nil {
		t.Fatalf("TransformEvent: %v", err)
	}

	var decoded map[string]interface{}
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}

	if decoded["event_type"] != "birth" {
		t.Errorf("event_type = %v, want \"birth\"", decoded["event_type"])
	}
}

// ── WotanPublisher tests ────────────────────────────────────────────────────

// fakeWotan answers the two REST calls the publisher makes the way
// services/wotan's handlers do: join returns an approved subscriber, and
// publish wants {"subscriber_id", "payload"} with that ID and a non-empty
// payload string, else 400. The old fake accepted any body, which is how
// a publisher that POSTed the raw batch passed its test and failed live.
type fakeWotan struct {
	subscriberID string
	payloads     map[string][]string // topic -> payload strings accepted
	rejected     int
	reject       bool // answer every publish 400
}

func (f *fakeWotan) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api/v1/topics/")
	switch {
	case strings.HasSuffix(path, "/subscribe"):
		topic := strings.TrimSuffix(path, "/subscribe")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"subscriber": map[string]string{
			"subscriber_id": f.subscriberID, "topic": topic, "display_name": "trace-collector", "status": "approved",
		}})
	case strings.HasSuffix(path, "/publish"):
		topic := strings.TrimSuffix(path, "/publish")
		var req struct {
			SubscriberID string `json:"subscriber_id"`
			Payload      string `json:"payload"`
		}
		if f.reject || json.NewDecoder(r.Body).Decode(&req) != nil || req.Payload == "" || req.SubscriberID != f.subscriberID {
			f.rejected++
			http.Error(w, `{"error":"invalid request body"}`, http.StatusBadRequest)
			return
		}
		f.payloads[topic] = append(f.payloads[topic], req.Payload)
		w.WriteHeader(http.StatusCreated)
	default:
		http.NotFound(w, r)
	}
}

func TestWotanPublisher_PublishBatch(t *testing.T) {
	f := &fakeWotan{subscriberID: "6f1c2d3e-0000-4000-8000-000000000001", payloads: map[string][]string{}}
	srv := httptest.NewServer(f)
	defer srv.Close()

	addr := strings.TrimPrefix(srv.URL, "http://")
	pub := NewWotanPublisher(testWotan(t, addr), 100, 50*time.Millisecond)

	events := []*ebpf.AnamnesisEvent{
		makeEvent(ebpf.EventBirth, 0, 0x1234, 1000),
		makeEvent(ebpf.EventHop, 1, 0x1234, 2000),
	}

	ctx := context.Background()
	if err := pub.PublishBatch(ctx, TopicBirth, events); err != nil {
		t.Fatalf("PublishBatch: %v (fake rejected %d)", err, f.rejected)
	}
	if !pub.IsConnected() {
		t.Error("expected connected after publish")
	}
	got := f.payloads[TopicBirth]
	if len(got) != 1 {
		t.Fatalf("want one accepted publish on %s, got %d (rejected %d)", TopicBirth, len(got), f.rejected)
	}
	var decoded []map[string]any
	if err := json.Unmarshal([]byte(got[0]), &decoded); err != nil || len(decoded) != 2 {
		t.Fatalf("payload is not the 2-event batch: %v %s", err, got[0])
	}

	// A JSON object (the latency path) goes out as the payload string too.
	if err := pub.PublishRaw(ctx, "traces.latency", []byte(`{"latency_ns":1}`)); err != nil {
		t.Fatalf("PublishRaw: %v", err)
	}
	if p := f.payloads["traces.latency"]; len(p) != 1 || p[0] != `{"latency_ns":1}` {
		t.Fatalf("latency payload = %v", p)
	}
}

// A rejected publish is an error, not a success: the old path never read
// the status, so 400s counted as published and connected stayed true.
func TestWotanPublisher_RejectedIsError(t *testing.T) {
	f := &fakeWotan{subscriberID: "6f1c2d3e-0000-4000-8000-000000000002", payloads: map[string][]string{}, reject: true}
	srv := httptest.NewServer(f)
	defer srv.Close()
	pub := NewWotanPublisher(testWotan(t, strings.TrimPrefix(srv.URL, "http://")), 100, 50*time.Millisecond)
	err := pub.PublishBatch(context.Background(), TopicBirth, []*ebpf.AnamnesisEvent{makeEvent(ebpf.EventBirth, 0, 1, 1)})
	if err == nil {
		t.Fatal("a 400 from Wotan was reported as published")
	}
	if pub.IsConnected() {
		t.Error("connected stayed true after a rejected publish")
	}
	if err := pub.PublishRaw(context.Background(), "traces.latency", []byte(`{}`)); err == nil {
		t.Fatal("PublishRaw swallowed a 400")
	}
}

func TestWotanPublisher_EmptyBatch(t *testing.T) {
	pub := NewWotanPublisher(testWotan(t, "127.0.0.1:1"), 100, 50*time.Millisecond)
	err := pub.PublishBatch(context.Background(), TopicBirth, nil)
	if err != nil {
		t.Fatalf("empty batch should not error: %v", err)
	}
}

// ── Health handler tests ────────────────────────────────────────────────────

func TestHealthHandler(t *testing.T) {
	pub := NewWotanPublisher(testWotan(t, "127.0.0.1:1"), 100, 50*time.Millisecond)
	fc := NewFlowCorrelator(60 * time.Second)

	handler := &healthHandler{
		publisher:  pub,
		correlator: fc,
	}

	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", w.Code)
	}

	var body map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}

	if body["status"] != "ok" {
		t.Errorf("status = %v, want \"ok\"", body["status"])
	}
}

// The latency sweep runs every 2 s by default. The old sweep ran every 200 ms
// and cost most of a core (FND-044), so an interval under 500 ms is refused.
func TestLatencySweepIntervalFlag(t *testing.T) {
	f := flag.Lookup("latency-sweep-interval")
	if f == nil {
		t.Fatal("no --latency-sweep-interval flag")
	}
	if f.DefValue != "2s" {
		t.Fatalf("default = %s, want 2s", f.DefValue)
	}
	if err := checkLatencySweepInterval(2 * time.Second); err != nil {
		t.Fatalf("the default is refused: %v", err)
	}
	if err := checkLatencySweepInterval(500 * time.Millisecond); err != nil {
		t.Fatalf("the minimum is refused: %v", err)
	}
	for _, d := range []time.Duration{100 * time.Millisecond, 0, -time.Second} {
		err := checkLatencySweepInterval(d)
		if err == nil || !strings.Contains(err.Error(), "at least 500ms") {
			t.Fatalf("%v: err = %v, want a refusal naming the minimum (500ms)", d, err)
		}
	}
}
