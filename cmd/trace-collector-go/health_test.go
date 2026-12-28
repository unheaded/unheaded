// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package main

import (
	"encoding/json"
	"flag"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// ── HealthHandler tests ───────────────────────────────────────────────────

func TestHealthHandler_AllLoaded(t *testing.T) {
	state := NewCollectorState()
	state.Programs = []ProgramStatus{
		{Name: "packet_marker", Enabled: true, Loaded: true},
		{Name: "flow_tracker", Enabled: true, Loaded: true},
		{Name: "latency_probe", Enabled: true, Loaded: true},
	}
	pubConfig := DefaultTracePublisherConfig()
	state.Publisher = NewTracePublisher(pubConfig)

	handler := &HealthHandler{State: state}
	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", w.Code)
	}

	var body map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}

	if body["status"] != "healthy" {
		t.Errorf("status = %v, want \"healthy\"", body["status"])
	}
}

func TestHealthHandler_Unhealthy(t *testing.T) {
	state := NewCollectorState()
	state.Programs = []ProgramStatus{
		{Name: "packet_marker", Enabled: true, Loaded: true},
		{Name: "flow_tracker", Enabled: true, Loaded: false},   // Not loaded!
		{Name: "latency_probe", Enabled: false, Loaded: false}, // Disabled, OK
	}

	handler := &HealthHandler{State: state}
	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("status = %d, want 503", w.Code)
	}

	var body map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}

	if body["status"] != "unhealthy" {
		t.Errorf("status = %v, want \"unhealthy\"", body["status"])
	}
}

func TestHealthHandler_DisabledProgramsOK(t *testing.T) {
	state := NewCollectorState()
	state.Programs = []ProgramStatus{
		{Name: "packet_marker", Enabled: false, Loaded: false},
		{Name: "flow_tracker", Enabled: false, Loaded: false},
		{Name: "latency_probe", Enabled: false, Loaded: false},
	}

	handler := &HealthHandler{State: state}
	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("status = %d, want 200 (all disabled = healthy)", w.Code)
	}
}

func TestHealthHandler_ProgramsInResponse(t *testing.T) {
	state := NewCollectorState()
	state.Programs = []ProgramStatus{
		{Name: "packet_marker", Enabled: true, Loaded: true},
	}

	handler := &HealthHandler{State: state}
	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	var body struct {
		Programs []ProgramStatus `json:"programs"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}

	if len(body.Programs) != 1 {
		t.Fatalf("expected 1 program, got %d", len(body.Programs))
	}
	if body.Programs[0].Name != "packet_marker" {
		t.Errorf("program name = %q, want \"packet_marker\"", body.Programs[0].Name)
	}
}

// ── ReadyHandler tests ────────────────────────────────────────────────────

func TestReadyHandler_NotReady(t *testing.T) {
	state := NewCollectorState()

	handler := &ReadyHandler{State: state}
	req := httptest.NewRequest(http.MethodGet, "/ready", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("status = %d, want 503", w.Code)
	}

	var body map[string]interface{}
	json.Unmarshal(w.Body.Bytes(), &body)
	if body["status"] != "not_ready" {
		t.Errorf("status = %v, want \"not_ready\"", body["status"])
	}
}

// allLoaded is a collector whose three programs are in the kernel.
func allLoaded() *CollectorState {
	state := NewCollectorState()
	state.EventWindow = 5 * time.Minute
	state.Programs = []ProgramStatus{
		{Name: "packet_marker", Enabled: true, Loaded: true},
		{Name: "flow_tracker", Enabled: true, Loaded: true},
		{Name: "latency_probe", Enabled: true, Loaded: true},
	}
	return state
}

// Ready is "packets are seen now": not the first event of last week, and not
// a program that was never attached.
func TestReadyHandler_SaysWhetherPacketsAreSeen(t *testing.T) {
	ago := func(d time.Duration) func(*CollectorState) {
		return func(s *CollectorState) { s.SawPacket(); s.started = s.started.Add(-d) }
	}
	for name, c := range map[string]struct {
		set    func(*CollectorState)
		code   int
		reason string
	}{
		"no event yet":                {func(*CollectorState) {}, 503, "no packet event yet"},
		"an event now":                {func(s *CollectorState) { s.SawPacket() }, 200, ""},
		"an event four minutes ago":   {ago(4 * time.Minute), 200, ""},
		"an event six minutes ago":    {ago(6 * time.Minute), 503, "for more than 5m"},
		"six minutes, then one again": {func(s *CollectorState) { ago(6 * time.Minute)(s); s.SawPacket() }, 200, ""},
		"a quiet interface, window 0": {func(s *CollectorState) { s.EventWindow = 0 }, 200, ""},
		"starting":                    {func(s *CollectorState) { s.Programs = nil; s.SawPacket() }, 503, "starting"},
		"one is not loaded":           {func(s *CollectorState) { s.Programs[1].Loaded = false; s.SawPacket() }, 503, "flow_tracker is not loaded"},
		"one is switched off":         {func(s *CollectorState) { s.Programs[1] = ProgramStatus{Name: "flow_tracker"}; s.SawPacket() }, 200, ""},
		"not attached":                {func(s *CollectorState) { s.AttachFailed = true; s.SawPacket() }, 503, "not attached"},
		"packet_marker switched off":  {func(s *CollectorState) { s.Programs[0] = ProgramStatus{Name: "packet_marker"} }, 200, ""},
	} {
		t.Run(name, func(t *testing.T) {
			state := allLoaded()
			c.set(state)
			w := httptest.NewRecorder()
			(&ReadyHandler{State: state}).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/ready", nil))
			if w.Code != c.code || !strings.Contains(w.Body.String(), c.reason) {
				t.Errorf("/ready = %d %s, want %d with %q", w.Code, w.Body.String(), c.code, c.reason)
			}
			h := httptest.NewRecorder()
			(&HealthHandler{State: state}).ServeHTTP(h, httptest.NewRequest(http.MethodGet, "/health", nil))
			if loaded := name != "one is not loaded"; (h.Code == http.StatusOK) != loaded {
				t.Errorf("/health = %d: it says whether the programs are loaded and nothing else", h.Code)
			}
		})
	}
}

// The window is the flag's, and a failed attach is what the state records.
func TestCollectorStateReadyIsWired(t *testing.T) {
	if got := NewCollectorState().EventWindow; got != 5*time.Minute {
		t.Errorf("the default window is %s, want 5m", got)
	}
	if err := flag.Set("ready-event-window", "7m"); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = flag.Set("ready-event-window", "5m") }()
	if got := NewCollectorState().EventWindow; got != 7*time.Minute {
		t.Errorf("--ready-event-window 7m gives %s", got)
	}
	loader := NewMockBPFLoader() // nothing loaded: it refuses to attach
	programs := []ProgramStatus{{Name: progPacketMarker, Enabled: true, Loaded: true}}
	state := NewCollectorState()
	if err := state.attach(loader, "lo", programs); err == nil || !strings.Contains(state.notReady(), "not attached") {
		t.Errorf("a refused attach: %v, not ready for %q", err, state.notReady())
	}
	if err := loader.Load("/x/packet-marker"); err != nil {
		t.Fatal(err)
	}
	if err := state.attach(loader, "lo", programs); err != nil || state.notReady() != "no packet event yet" {
		t.Errorf("attached: %v, not ready for %q", err, state.notReady())
	}
}

// Every event counts as seen, the collector's own too; only the others are
// recorded and go on.
func TestFeedPackets(t *testing.T) {
	entry := func(port uint16) *TraceEntry {
		return makeTraceEntry(net.ParseIP("10.0.0.1"), net.ParseIP("10.0.0.2"), port, 443, 6, 1)
	}
	run := func(ports ...uint16) (*CollectorState, int) {
		ch := make(chan *TraceEntry, len(ports))
		for _, p := range ports {
			ch <- entry(p)
		}
		close(ch)
		state, passed := allLoaded(), 0
		feedPackets(ch, state, func(e *TraceEntry) bool { return e.SrcPort == 1 }, func(*TraceEntry) { passed++ })
		return state, passed
	}
	if state, passed := run(1); state.notReady() != "" || state.EventsProcessed != 0 || passed != 0 {
		t.Errorf("its own packet: %q, %d recorded, %d passed on; want ready, 0, 0", state.notReady(), state.EventsProcessed, passed)
	}
	if state, passed := run(1, 2, 3); state.EventsProcessed != 2 || passed != 2 {
		t.Errorf("one of its own and two others: %d recorded, %d passed on, want 2 and 2", state.EventsProcessed, passed)
	}
	if state, _ := run(); state.notReady() == "" {
		t.Error("ready with no event")
	}
}

// ── TracesHandler tests ───────────────────────────────────────────────────

func TestTracesHandler_Empty(t *testing.T) {
	state := NewCollectorState()

	handler := &TracesHandler{State: state}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/traces", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", w.Code)
	}

	var body struct {
		Count  int                 `json:"count"`
		Traces []*recentTraceEntry `json:"traces"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}

	if body.Count != 0 {
		t.Errorf("count = %d, want 0", body.Count)
	}
}

func TestTracesHandler_WithEntries(t *testing.T) {
	state := NewCollectorState()

	// Add some trace entries
	for i := 0; i < 5; i++ {
		te := makeTraceEntry(
			net.ParseIP("10.0.0.1"),
			net.ParseIP("10.0.0.2"),
			uint16(8080+i), 443, 6, uint64(i*1000),
		)
		state.RecordTrace(te)
	}

	handler := &TracesHandler{State: state}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/traces", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	var body struct {
		Count  int                 `json:"count"`
		Traces []*recentTraceEntry `json:"traces"`
	}
	json.Unmarshal(w.Body.Bytes(), &body)

	if body.Count != 5 {
		t.Errorf("count = %d, want 5", body.Count)
	}
}

// ── StatsHandler tests ────────────────────────────────────────────────────

func TestStatsHandler_Basic(t *testing.T) {
	state := NewCollectorState()
	pubConfig := DefaultTracePublisherConfig()
	state.Publisher = NewTracePublisher(pubConfig)
	state.PacketCorrelator = NewPacketCorrelator(DefaultPacketCorrelatorConfig())

	handler := &StatsHandler{State: state}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/stats", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", w.Code)
	}

	var body map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}

	if _, ok := body["events_processed"]; !ok {
		t.Error("missing events_processed in stats response")
	}
	if _, ok := body["publisher"]; !ok {
		t.Error("missing publisher in stats response")
	}
}

func TestStatsHandler_NilComponents(t *testing.T) {
	state := NewCollectorState()

	handler := &StatsHandler{State: state}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/stats", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", w.Code)
	}
}

// ── CollectorState tests ──────────────────────────────────────────────────

func TestCollectorState_RecordAndRetrieve(t *testing.T) {
	state := NewCollectorState()

	// Record 10 entries
	for i := 0; i < 10; i++ {
		te := makeTraceEntry(
			net.ParseIP("10.0.0.1"),
			net.ParseIP("10.0.0.2"),
			uint16(1000+i), 80, 6, uint64(i*1000),
		)
		state.RecordTrace(te)
	}

	traces := state.GetRecentTraces(5)
	if len(traces) != 5 {
		t.Errorf("GetRecentTraces(5) returned %d, want 5", len(traces))
	}

	// Should be newest first (descending SrcPort)
	if traces[0].SrcPort != 1009 {
		t.Errorf("newest trace SrcPort = %d, want 1009", traces[0].SrcPort)
	}
}

func TestCollectorState_RingBufferWrap(t *testing.T) {
	state := NewCollectorState()

	// Fill more than maxRecentTraces
	for i := 0; i < maxRecentTraces+50; i++ {
		te := makeTraceEntry(
			net.ParseIP("10.0.0.1"),
			net.ParseIP("10.0.0.2"),
			uint16(i%65536), 80, 6, uint64(i*1000),
		)
		state.RecordTrace(te)
	}

	traces := state.GetRecentTraces(maxRecentTraces)
	if len(traces) != maxRecentTraces {
		t.Fatalf("GetRecentTraces(%d) returned %d", maxRecentTraces, len(traces))
	}
	// Newest first, and the 50 oldest are the ones written over.
	if first, last := traces[0].SrcPort, traces[maxRecentTraces-1].SrcPort; first != maxRecentTraces+49 || last != 50 {
		t.Errorf("newest %d, oldest %d; want %d and 50", first, last, maxRecentTraces+49)
	}
}

func TestCollectorState_RecordAnamnesisEvent(t *testing.T) {
	state := NewCollectorState()
	state.RecordAnamnesisEvent()
	state.RecordAnamnesisEvent()
	state.RecordAnamnesisEvent()

	if state.EventsProcessed != 3 {
		t.Errorf("EventsProcessed = %d, want 3", state.EventsProcessed)
	}
}
