// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"unheaded/cmd/dashboard-backend/internal/events"
	"unheaded/cmd/dashboard-backend/internal/health"
	"unheaded/pkg/logger"
)

// testLogger creates a discard logger for testing.
func testLogger() *logger.Logger {
	return logger.New(io.Discard)
}

// newTestServer creates a Server with default config for testing.
func newTestServer(t *testing.T) *Server {
	t.Helper()
	config := testConfig()
	config.WotanAddr = "localhost:19999"
	log := testLogger()
	srv, err := NewServer(config, log)
	if err != nil {
		t.Fatalf("NewServer failed: %v", err)
	}
	return srv
}

// newStartedTestServer creates and starts a Server, registering cleanup.
func newStartedTestServer(t *testing.T) *Server {
	t.Helper()
	srv := newTestServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer shutCancel()
		srv.Shutdown(shutCtx)
	})
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	return srv
}

// ---- Config Tests ----

func TestDefaultConfig(t *testing.T) {
	cfg := DefaultConfig()
	if cfg.ListenAddr == "" {
		t.Error("expected non-empty ListenAddr")
	}
	if cfg.ReadTimeout != 15*time.Second {
		t.Errorf("ReadTimeout = %v, want 15s", cfg.ReadTimeout)
	}
	if cfg.WriteTimeout != 15*time.Second {
		t.Errorf("WriteTimeout = %v, want 15s", cfg.WriteTimeout)
	}
	if cfg.WotanAddr != "localhost:18000" {
		t.Errorf("WotanAddr = %q, want localhost:18000", cfg.WotanAddr)
	}
	if cfg.ServiceName != "dashboard-backend" {
		t.Errorf("ServiceName = %q, want dashboard-backend", cfg.ServiceName)
	}
}

func TestConfigValidate_NilConfig(t *testing.T) {
	var cfg *Config
	err := cfg.Validate()
	if err != ErrNilConfig {
		t.Errorf("expected ErrNilConfig, got %v", err)
	}
}

func TestConfigValidate_MissingWotanAddr(t *testing.T) {
	cfg := &Config{
		ListenAddr: ":8080",
		WotanAddr:  "",
	}
	err := cfg.Validate()
	if err == nil || !strings.Contains(err.Error(), "wotan address required") {
		t.Errorf("expected wotan address error, got %v", err)
	}
}

func TestConfigValidate_DefaultsFilled(t *testing.T) {
	cfg := &Config{
		WotanAddr: "localhost:18001",
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if cfg.ListenAddr == "" {
		t.Error("expected ListenAddr to be set")
	}
	if cfg.ReadTimeout == 0 {
		t.Error("expected ReadTimeout to be set")
	}
	if cfg.WriteTimeout == 0 {
		t.Error("expected WriteTimeout to be set")
	}
	if cfg.ServiceName == "" {
		t.Error("expected ServiceName to be set")
	}
	if cfg.WebSocketConfig == nil {
		t.Error("expected WebSocketConfig to be set")
	}
	if cfg.HealthConfig == nil {
		t.Error("expected HealthConfig to be set")
	}
	if cfg.EventsConfig == nil {
		t.Error("expected EventsConfig to be set")
	}
}

// ---- NewServer Tests ----

func TestNewServer_NilLogger(t *testing.T) {
	config := testConfig()
	config.WotanAddr = "localhost:19999"
	srv, err := NewServer(config, nil)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	if srv == nil {
		t.Fatal("expected non-nil server")
	}
}

func TestNewServer_InvalidConfig(t *testing.T) {
	cfg := &Config{WotanAddr: ""}
	_, err := NewServer(cfg, testLogger())
	if err == nil {
		t.Fatal("expected error for empty wotan addr")
	}
}

// ---- Health / Ready Endpoints ----

func TestHandleHealth(t *testing.T) {
	srv := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	w := httptest.NewRecorder()
	srv.handleHealth(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	var resp map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp["status"] != "healthy" {
		t.Errorf("status = %q, want healthy", resp["status"])
	}
}

func TestHandleReady_NotStarted(t *testing.T) {
	srv := newTestServer(t)
	// Server is not started yet, started = false
	srv.started = false
	req := httptest.NewRequest(http.MethodGet, "/ready", nil)
	w := httptest.NewRecorder()
	srv.handleReady(w, req)

	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", w.Code)
	}
}

func TestHandleReady_Started(t *testing.T) {
	srv := newStartedTestServer(t)
	// The test server names a Wotan address and holds no client: since
	// 2026-12-22 that is a bus that cannot be used and fails /ready
	// (wotan_absent_test.go). This test is about a started server whose
	// dependencies answer.
	srv.readyState.list = func() []readyCheck { return nil }
	req := httptest.NewRequest(http.MethodGet, "/ready", nil)
	w := httptest.NewRecorder()
	srv.handleReady(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	var resp map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp["status"] != "ready" {
		t.Errorf("status = %q, want ready", resp["status"])
	}
}

// ---- API Metrics Endpoint ----

func TestHandleAPIMetrics_MethodNotAllowed(t *testing.T) {
	srv := newTestServer(t)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/metrics", nil)
	w := httptest.NewRecorder()
	srv.handleAPIMetrics(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("status = %d, want 405", w.Code)
	}
}

func TestHandleAPIMetrics_GET(t *testing.T) {
	srv := newVMServer(t, &fakeVM{}) // VictoriaMetrics answers, with no data
	req := httptest.NewRequest(http.MethodGet, "/api/v1/metrics", nil)
	w := httptest.NewRecorder()
	srv.handleAPIMetrics(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
}

// ---- MetricsQuery Endpoint ----

func TestHandleMetricsQuery_MethodNotAllowed(t *testing.T) {
	srv := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/metrics/query", nil)
	w := httptest.NewRecorder()
	srv.handleMetricsQuery(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("status = %d, want 405", w.Code)
	}
}

func TestHandleMetricsQuery_InvalidJSON(t *testing.T) {
	srv := newTestServer(t)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/metrics/query", strings.NewReader("not json"))
	w := httptest.NewRecorder()
	srv.handleMetricsQuery(w, req)
	if w.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", w.Code)
	}
}

// The span asked for is the span VictoriaMetrics is asked for: the last hour
// when none is named, seven days at the most, none in the future.
func TestHandleMetricsQuery_Span(t *testing.T) {
	var asked url.Values
	vm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = r.URL.Query()
		_, _ = io.WriteString(w, `{"status":"success","data":{"resultType":"matrix","result":[]}}`)
	}))
	defer vm.Close()
	cfg := testConfig()
	cfg.WotanAddr, cfg.VMUrl = "localhost:19999", vm.URL
	srv, err := NewServer(cfg, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	ago := func(d time.Duration) string { return time.Now().Add(-d).Format(time.RFC3339) }
	for _, c := range []struct {
		body string
		want time.Duration // 0: refused
	}{
		{`{"name":"m","since_duration":"5m"}`, 5 * time.Minute},
		{`{"name":"m","since":"` + ago(2*time.Hour) + `"}`, 2 * time.Hour},
		{`{"name":"m"}`, time.Hour},
		{`{"name":"m","since_duration":"167h"}`, 167 * time.Hour},
		{`{"name":"m","since_duration":"169h"}`, 0},
		{`{"name":"m","since":"` + ago(169*time.Hour) + `"}`, 0},
		{`{"name":"m","since":"` + ago(-time.Hour) + `"}`, 0},
		{`{"name":"m","since_duration":"-5m"}`, 0},
		{`{"name":"m","labels":{"x":"` + strings.Repeat("a", 1<<20) + `"}}`, 0},
	} {
		asked = nil
		w := httptest.NewRecorder()
		srv.handleMetricsQuery(w, httptest.NewRequest(http.MethodPost, "/api/v1/metrics/query", strings.NewReader(c.body)))
		if len(c.body) > 100 {
			c.body = c.body[:100]
		}
		if c.want == 0 {
			if w.Code != http.StatusBadRequest || asked != nil {
				t.Errorf("%s: %d, VictoriaMetrics asked %v; want 400 and no question", c.body, w.Code, asked)
			}
			continue
		}
		start, _ := strconv.ParseInt(asked.Get("start"), 10, 64)
		end, _ := strconv.ParseInt(asked.Get("end"), 10, 64)
		if got := time.Duration(end-start) * time.Second; w.Code != http.StatusOK || (got-c.want).Abs() > 2*time.Second {
			t.Errorf("%s: %d, asked for %v, want %v", c.body, w.Code, got, c.want)
		}
		if step, _ := strconv.Atoi(asked.Get("step")); step < 15 || (c.want > time.Hour && step != int(got240(c.want))) {
			t.Errorf("%s: step %d s", c.body, step)
		}
	}
}

func got240(span time.Duration) float64 { return (span / 240).Seconds() }

func TestHandleMetricsQuery_InvalidDuration(t *testing.T) {
	srv := newTestServer(t)
	body := `{"since_duration":"bad"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/metrics/query", strings.NewReader(body))
	w := httptest.NewRecorder()
	srv.handleMetricsQuery(w, req)
	if w.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", w.Code)
	}
}

func TestHandleMetricsQuery_InvalidSinceTime(t *testing.T) {
	srv := newTestServer(t)
	body := `{"since":"not-a-time"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/metrics/query", strings.NewReader(body))
	w := httptest.NewRecorder()
	srv.handleMetricsQuery(w, req)
	if w.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", w.Code)
	}
}

// ---- Events Endpoints ----

func TestHandleEvents_MethodNotAllowed(t *testing.T) {
	srv := newTestServer(t)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/events", nil)
	w := httptest.NewRecorder()
	srv.handleEvents(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("status = %d, want 405", w.Code)
	}
}

func TestHandleEvents_GET(t *testing.T) {
	srv := newTestServer(t)
	for i := range 150 {
		srv.eventStreamer.PublishEvent(events.Event{ID: strconv.Itoa(i), Type: events.EventTypeSystem, Severity: events.SeverityInfo, Source: "bulk"})
	}
	srv.eventStreamer.PublishEvent(events.Event{ID: "a", Type: events.EventTypeAlert, Severity: events.SeverityInfo, Source: "one"})
	srv.eventStreamer.PublishEvent(events.Event{ID: "b", Type: events.EventTypeSystem, Severity: events.SeverityCritical, Source: "two"})
	for query, want := range map[string]int{
		"": 100, "?limit=10": 10, "?limit=1000": 152, "?limit=1001": 100, "?limit=0": 100, "?limit=x": 100,
		"?type=alert": 1, "?severity=critical": 1, "?source=two": 1, "?source=two&type=alert": 0,
	} {
		code, resp := getJSON(t, srv.handleEvents, "/api/v1/events"+query)
		list, _ := resp["events"].([]any)
		if code != http.StatusOK || len(list) != want || resp["count"] != float64(want) {
			t.Errorf("%q: %d, %d events, count %v; want %d", query, code, len(list), resp["count"], want)
		}
	}
}

func TestHandleEventsSummary_MethodNotAllowed(t *testing.T) {
	srv := newTestServer(t)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/events/summary", nil)
	w := httptest.NewRecorder()
	srv.handleEventsSummary(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("status = %d, want 405", w.Code)
	}
}

func TestHandleEventsSummary_GET(t *testing.T) {
	srv := newStartedTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/events/summary", nil)
	w := httptest.NewRecorder()
	srv.handleEventsSummary(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
}

// ---- System Health Endpoint ----

func TestHandleSystemHealth_MethodNotAllowed(t *testing.T) {
	srv := newTestServer(t)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/health", nil)
	w := httptest.NewRecorder()
	srv.handleSystemHealth(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("status = %d, want 405", w.Code)
	}
}

func TestHandleSystemHealth_GET(t *testing.T) {
	srv := newStartedTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	w := httptest.NewRecorder()
	srv.handleSystemHealth(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
}

// ---- Service Health Endpoint ----

func TestHandleServiceHealth_MethodNotAllowed(t *testing.T) {
	srv := newTestServer(t)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/health/wotan", nil)
	w := httptest.NewRecorder()
	srv.handleServiceHealth(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("status = %d, want 405", w.Code)
	}
}

func TestHandleServiceHealth_EmptyName(t *testing.T) {
	srv := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/health/", nil)
	w := httptest.NewRecorder()
	srv.handleServiceHealth(w, req)
	if w.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", w.Code)
	}
}

func TestHandleServiceHealth_NotFound(t *testing.T) {
	srv := newStartedTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/health/nonexistent", nil)
	w := httptest.NewRecorder()
	srv.handleServiceHealth(w, req)
	if w.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404", w.Code)
	}
}

// ---- Flows Endpoint ----

func TestHandleFlows_MethodNotAllowed(t *testing.T) {
	srv := newTestServer(t)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/flows", nil)
	w := httptest.NewRecorder()
	srv.handleFlows(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("status = %d, want 405", w.Code)
	}
}

func TestHandleFlows_NoEBPF(t *testing.T) {
	srv := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/flows", nil)
	w := httptest.NewRecorder()
	srv.handleFlows(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("status = %d, want 503", w.Code)
	}
}

// ---- Stats Endpoint ----

func TestHandleStats_MethodNotAllowed(t *testing.T) {
	srv := newTestServer(t)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/stats", nil)
	w := httptest.NewRecorder()
	srv.handleStats(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("status = %d, want 405", w.Code)
	}
}

func TestHandleStats_GET(t *testing.T) {
	srv := newStartedTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/stats", nil)
	w := httptest.NewRecorder()
	srv.handleStats(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	var resp map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if _, ok := resp["server"]; !ok {
		t.Error("expected 'server' key")
	}
	if _, ok := resp["health"]; !ok {
		t.Error("expected 'health' key")
	}
}

// ---- Traces Endpoints ----

func TestHandleTraces_MethodNotAllowed(t *testing.T) {
	srv := newTestServer(t)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/traces", nil)
	w := httptest.NewRecorder()
	srv.handleTraces(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("status = %d, want 405", w.Code)
	}
}

func TestHandleTraces_EmptyBuffer(t *testing.T) {
	srv := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/traces", nil)
	w := httptest.NewRecorder()
	srv.handleTraces(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	var resp map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp["source"] != "pipeline_buffer" {
		t.Errorf("source = %v, want pipeline_buffer", resp["source"])
	}
}

func TestHandleTraces_WithLimit(t *testing.T) {
	srv := newTestServer(t)
	// Add some trace events
	for i := 0; i < 5; i++ {
		srv.traceBuffer.Add(TraceEvent{TraceID: "t" + string(rune('0'+i))})
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/traces?limit=3", nil)
	w := httptest.NewRecorder()
	srv.handleTraces(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	var resp map[string]interface{}
	json.Unmarshal(w.Body.Bytes(), &resp)
	traces := resp["traces"].([]interface{})
	if len(traces) != 3 {
		t.Errorf("got %d traces, want 3", len(traces))
	}
	if resp["has_more"] != true {
		t.Error("expected has_more=true")
	}
}

// More than 1000 is not given: the default is.
func TestHandleTraces_LimitIsBounded(t *testing.T) {
	srv := newTestServer(t)
	for range 150 {
		srv.traceBuffer.Add(TraceEvent{TraceID: "t"})
	}
	for query, want := range map[string]int{"": 100, "?limit=150": 150, "?limit=1001": 100, "?limit=-1": 100} {
		code, resp := getJSON(t, srv.handleTraces, "/api/v1/traces"+query)
		if list, _ := resp["traces"].([]any); code != http.StatusOK || len(list) != want {
			t.Errorf("%q: %d, %d traces, want %d", query, code, len(list), want)
		}
	}
}

func TestHandleTraceByID_MethodNotAllowed(t *testing.T) {
	srv := newTestServer(t)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/traces/abc", nil)
	w := httptest.NewRecorder()
	srv.handleTraceByID(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("status = %d, want 405", w.Code)
	}
}

func TestHandleTraceByID_EmptyID(t *testing.T) {
	srv := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/traces/", nil)
	w := httptest.NewRecorder()
	srv.handleTraceByID(w, req)
	if w.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", w.Code)
	}
}

func TestHandleTraceByID_NoCollector(t *testing.T) {
	srv := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/traces/some-id", nil)
	w := httptest.NewRecorder()
	srv.handleTraceByID(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("status = %d, want 503", w.Code)
	}
}

// ---- Aggregated Endpoints ----

func TestHandleAggregated_MethodNotAllowed(t *testing.T) {
	srv := newTestServer(t)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/aggregated", nil)
	w := httptest.NewRecorder()
	srv.handleAggregated(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("status = %d, want 405", w.Code)
	}
}

func TestHandleAggregated_GET(t *testing.T) {
	srv := newVMServer(t, &fakeVM{}) // VictoriaMetrics answers, with no data
	req := httptest.NewRequest(http.MethodGet, "/api/v1/aggregated", nil)
	w := httptest.NewRecorder()
	srv.handleAggregated(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	var resp map[string]interface{}
	json.Unmarshal(w.Body.Bytes(), &resp)
	if _, ok := resp["metrics"]; !ok {
		t.Error("expected 'metrics' key")
	}
	if _, ok := resp["health"]; !ok {
		t.Error("expected 'health' key")
	}
	if _, ok := resp["events"]; !ok {
		t.Error("expected 'events' key")
	}
	if _, ok := resp["stream"]; !ok {
		t.Error("expected 'stream' key")
	}
}

func TestHandleAggregatedMetrics_MethodNotAllowed(t *testing.T) {
	srv := newTestServer(t)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/aggregated/metrics", nil)
	w := httptest.NewRecorder()
	srv.handleAggregatedMetrics(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("status = %d, want 405", w.Code)
	}
}

func TestHandleAggregatedMetrics_DefaultSince(t *testing.T) {
	srv := newVMServer(t, &fakeVM{}) // VictoriaMetrics answers, with no data
	req := httptest.NewRequest(http.MethodGet, "/api/v1/aggregated/metrics", nil)
	w := httptest.NewRecorder()
	srv.handleAggregatedMetrics(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
}

func TestHandleAggregatedHealth_MethodNotAllowed(t *testing.T) {
	srv := newTestServer(t)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/aggregated/health", nil)
	w := httptest.NewRecorder()
	srv.handleAggregatedHealth(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("status = %d, want 405", w.Code)
	}
}

// The one word for the whole says what the services say.
func TestHandleAggregatedHealth_GET(t *testing.T) {
	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"status":"healthy"}`)
	}))
	defer ok.Close()
	up := strings.TrimPrefix(ok.URL, "http://")
	for want, endpoints := range map[string]map[string]string{
		"healthy":   {"wotan": up, "timeguru": up},
		"unhealthy": {"wotan": up, "timeguru": "127.0.0.1:1"},
	} {
		cfg := testConfig()
		cfg.WotanAddr, cfg.ServiceEndpoints = "localhost:19999", endpoints
		cfg.HealthConfig = health.DefaultConfig()
		cfg.HealthConfig.FailureThreshold, cfg.HealthConfig.RecoveryThreshold = 1, 1
		srv, err := NewServer(cfg, testLogger())
		if err != nil {
			t.Fatal(err)
		}
		if code, resp := getJSON(t, srv.handleAggregatedHealth, "/api/v1/aggregated/health"); code != http.StatusOK || resp["overall"] != "unknown" {
			t.Errorf("before any check: %d %v, want unknown", code, resp["overall"])
		}
		startServer(t, srv)
		var overall any
		for deadline := time.Now().Add(20 * time.Second); overall != want; time.Sleep(5 * time.Millisecond) {
			_, resp := getJSON(t, srv.handleAggregatedHealth, "/api/v1/aggregated/health")
			if overall = resp["overall"]; time.Now().After(deadline) {
				t.Fatalf("overall %v, want %s", overall, want)
			}
		}
	}
}

// ---- Services Endpoints ----

func TestHandleServices_MethodNotAllowed(t *testing.T) {
	srv := newTestServer(t)
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/services", nil)
	w := httptest.NewRecorder()
	srv.handleServices(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("status = %d, want 405", w.Code)
	}
}

func TestHandleServices_GET(t *testing.T) {
	srv := newStartedTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/services", nil)
	w := httptest.NewRecorder()
	srv.handleServices(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	var resp map[string]interface{}
	json.Unmarshal(w.Body.Bytes(), &resp)
	if _, ok := resp["services"]; !ok {
		t.Error("expected 'services' key")
	}
}

// ---- ServiceByName Endpoints ----

// A configuration is made once, changed only under its own name, listed with
// a status nobody has measured, and gone when deleted.
func TestServiceConfigsLife(t *testing.T) {
	srv := newTestServer(t)
	ask := func(method, path, body string, want int) string {
		t.Helper()
		w := httptest.NewRecorder()
		srv.mux.ServeHTTP(w, httptest.NewRequest(method, "/api/v1/services"+path, strings.NewReader(body)))
		if w.Code != want {
			t.Errorf("%s %s: %d %s, want %d", method, path, w.Code, w.Body, want)
		}
		return w.Body.String()
	}
	config := func(name, about string) string {
		return `{"service":{"name":"` + name + `","description":"` + about + `"},"network":{"port":20900},"deployment":{"tier":"application","replicas":1},"runtime":{"binary":"x"}}`
	}
	ask(http.MethodPost, "", config("new-svc", "first"), http.StatusCreated)
	ask(http.MethodPost, "", config("new-svc", "second"), http.StatusConflict)
	if got := ask(http.MethodGet, "/new-svc", "", http.StatusOK); !strings.Contains(got, `"first"`) {
		t.Errorf("a refused create changed the configuration: %s", got)
	}
	ask(http.MethodPut, "/new-svc", config("other", "third"), http.StatusBadRequest)
	ask(http.MethodGet, "/other", "", http.StatusNotFound)
	ask(http.MethodPut, "/new-svc", config("new-svc", "fourth"), http.StatusOK)
	list := ask(http.MethodGet, "", "", http.StatusOK)
	if !strings.Contains(list, `"fourth"`) || !strings.Contains(list, `"unknown"`) || !strings.Contains(list, `"total":1`) {
		t.Errorf("list: %s", list)
	}
	ask(http.MethodDelete, "/new-svc", "", http.StatusOK)
	ask(http.MethodGet, "/new-svc", "", http.StatusNotFound)
}

// Without the Well there is no history, and the answer says so.
func TestHealthHistoryWithoutTheWell(t *testing.T) {
	code, resp := getJSON(t, newTestServer(t).handleHealthHistory, "/api/v1/health/history?service=wotan")
	if said, _ := resp["error"].(string); code != http.StatusServiceUnavailable || !strings.Contains(said, "unavailable") {
		t.Errorf("%d %v, want 503 and the reason", code, resp)
	}
}

// Every answer of the served handler carries them, a refusal too.
func TestSecurityHeadersAreServed(t *testing.T) {
	h := newTestServer(t).httpServer.Handler
	for _, path := range []string{"/health", "/api/v1/services", "/nothing-here"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		for name, want := range map[string]string{"X-Frame-Options": "DENY", "X-Content-Type-Options": "nosniff", "Referrer-Policy": "strict-origin-when-cross-origin"} {
			if got := w.Header().Get(name); got != want {
				t.Errorf("%s: %s = %q, want %q", path, name, got, want)
			}
		}
	}
}

func TestHandleServiceByName_EmptyName(t *testing.T) {
	srv := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/services/", nil)
	w := httptest.NewRecorder()
	srv.handleServiceByName(w, req)
	if w.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", w.Code)
	}
}

func TestHandleServiceByName_MethodNotAllowed(t *testing.T) {
	srv := newTestServer(t)
	req := httptest.NewRequest(http.MethodPatch, "/api/v1/services/test-svc", nil)
	w := httptest.NewRecorder()
	srv.handleServiceByName(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("status = %d, want 405", w.Code)
	}
}

func TestHandleServiceByNameGet_NotFound(t *testing.T) {
	srv := newStartedTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/services/nonexistent", nil)
	w := httptest.NewRecorder()
	srv.handleServiceByName(w, req)
	if w.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404", w.Code)
	}
}

func TestHandleServiceByNameDelete_NotFound(t *testing.T) {
	srv := newTestServer(t)
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/services/nonexistent", nil)
	w := httptest.NewRecorder()
	srv.handleServiceByName(w, req)
	if w.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404", w.Code)
	}
}

// ---- eBPF Endpoints (no ingestor) ----

func TestHandleLatency_MethodNotAllowed(t *testing.T) {
	srv := newTestServer(t)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/latency", nil)
	w := httptest.NewRecorder()
	srv.handleLatency(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("status = %d, want 405", w.Code)
	}
}

func TestHandleLatency_NoIngestor(t *testing.T) {
	srv := newVMServer(t, &fakeVM{}) // VictoriaMetrics answers, with no data
	req := httptest.NewRequest(http.MethodGet, "/api/v1/latency", nil)
	w := httptest.NewRecorder()
	srv.handleLatency(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	var resp map[string]interface{}
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp["data"] != nil {
		t.Errorf("expected data=nil, got %v", resp["data"])
	}
}

func TestHandleEBPFStats_MethodNotAllowed(t *testing.T) {
	srv := newTestServer(t)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/ebpf/stats", nil)
	w := httptest.NewRecorder()
	srv.handleEBPFStats(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("status = %d, want 405", w.Code)
	}
}

func TestHandleEBPFStats_NoIngestor(t *testing.T) {
	srv := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/ebpf/stats", nil)
	w := httptest.NewRecorder()
	srv.handleEBPFStats(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	var resp map[string]interface{}
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp["active"] != false {
		t.Errorf("expected active=false, got %v", resp["active"])
	}
}

func TestHandleEBPFEvents_MethodNotAllowed(t *testing.T) {
	srv := newTestServer(t)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/ebpf/events", nil)
	w := httptest.NewRecorder()
	srv.handleEBPFEvents(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("status = %d, want 405", w.Code)
	}
}

func TestHandleEBPFEvents_NoIngestor(t *testing.T) {
	srv := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/ebpf/events", nil)
	w := httptest.NewRecorder()
	srv.handleEBPFEvents(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	var resp map[string]interface{}
	json.Unmarshal(w.Body.Bytes(), &resp)
	count := resp["count"].(float64)
	if count != 0 {
		t.Errorf("expected count=0, got %v", count)
	}
}

// ---- Hosts Endpoint ----

func TestHandleHosts_MethodNotAllowed(t *testing.T) {
	srv := newTestServer(t)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/hosts", nil)
	w := httptest.NewRecorder()
	srv.handleHosts(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("status = %d, want 405", w.Code)
	}
}

func TestHandleHosts_GET(t *testing.T) {
	srv := newTestServer(t)
	// Override hosts to avoid real network calls
	srv.hosts = []KingdomHost{
		{ID: "local", Addr: "127.0.0.1", Type: "test", MetricsURL: ""},
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/hosts", nil)
	w := httptest.NewRecorder()
	srv.handleHosts(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	var resp map[string]interface{}
	json.Unmarshal(w.Body.Bytes(), &resp)
	hosts := resp["hosts"].([]interface{})
	if len(hosts) != 1 {
		t.Errorf("expected 1 host, got %d", len(hosts))
	}
}

func TestHandleHosts_RemoteHostOffline(t *testing.T) {
	srv := newTestServer(t)
	// Point to a non-existent server to test offline path
	srv.hosts = []KingdomHost{
		{ID: "remote", Addr: "192.0.2.1", Type: "bare-metal", MetricsURL: "http://127.0.0.1:1/metrics"},
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/hosts", nil)
	w := httptest.NewRecorder()
	srv.handleHosts(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	var resp map[string]interface{}
	json.Unmarshal(w.Body.Bytes(), &resp)
	hosts := resp["hosts"].([]interface{})
	host := hosts[0].(map[string]interface{})
	if host["online"] != false {
		t.Errorf("online = %v for a host that does not answer", host["online"])
	}
}

// ---- Infrastructure Endpoints ----

func TestHandleInfrastructure_MethodNotAllowed(t *testing.T) {
	srv := newTestServer(t)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/infrastructure", nil)
	w := httptest.NewRecorder()
	srv.handleInfrastructure(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("status = %d, want 405", w.Code)
	}
}

func TestHandleInfrastructure_GET(t *testing.T) {
	srv := newStartedTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/infrastructure", nil)
	w := httptest.NewRecorder()
	srv.handleInfrastructure(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	var resp map[string]interface{}
	json.Unmarshal(w.Body.Bytes(), &resp)
	// What is counted is said; what nothing measures is not.
	want := map[string]bool{"total_services": true, "healthy_services": true, "tier_breakdown": true, "updated_at": true}
	for k := range want {
		if _, ok := resp[k]; !ok {
			t.Errorf("%s is missing", k)
		}
	}
	for k, v := range resp {
		if !want[k] {
			t.Errorf("%s = %v: nothing measures it", k, v)
		}
	}
}

func TestHandleInfraContainers_MethodNotAllowed(t *testing.T) {
	srv := newTestServer(t)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/infrastructure/containers", nil)
	w := httptest.NewRecorder()
	srv.handleInfraContainers(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("status = %d, want 405", w.Code)
	}
}

func TestHandleInfraContainers_GET(t *testing.T) {
	srv := newStartedTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/infrastructure/containers", nil)
	w := httptest.NewRecorder()
	srv.handleInfraContainers(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	var resp map[string]interface{}
	json.Unmarshal(w.Body.Bytes(), &resp)
	if _, ok := resp["containers"]; !ok {
		t.Error("expected 'containers' key")
	}
}

// ---- Service Config Endpoint ----

func TestHandleServiceConfig_EmptyName(t *testing.T) {
	srv := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/services/config/", nil)
	w := httptest.NewRecorder()
	srv.handleServiceConfig(w, req)
	if w.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", w.Code)
	}
}

func TestHandleServiceConfig_NotFound(t *testing.T) {
	srv := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/services/config/nonexistent", nil)
	w := httptest.NewRecorder()
	srv.handleServiceConfig(w, req)
	if w.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404", w.Code)
	}
}

func TestHandleServiceConfig_MethodNotAllowed(t *testing.T) {
	srv := newTestServer(t)
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/services/config/test", nil)
	w := httptest.NewRecorder()
	srv.handleServiceConfig(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("status = %d, want 405", w.Code)
	}
}

// Config PUT replaced an in-memory copy nobody read and said "config_updated".
func TestHandleServiceConfig_PutIsRefused(t *testing.T) {
	srv := newTestServer(t)
	w := httptest.NewRecorder()
	srv.handleServiceConfig(w, httptest.NewRequest(http.MethodPut, "/api/v1/services/config/wotan", strings.NewReader("service:\n  name: wotan\n")))
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("PUT config: %d, want 405", w.Code)
	}
}

// ---- Stream Filter ----

func TestMatchesStreamFilter_TypeFilter(t *testing.T) {
	srv := newTestServer(t)

	msg := &StreamMessage{Type: "health", Service: "test"}
	filter := StreamFilter{Types: []string{"metrics", "trace"}}
	if srv.matchesStreamFilter(msg, filter) {
		t.Error("expected no match for type 'health' when filter is [metrics, trace]")
	}

	filter2 := StreamFilter{Types: []string{"health"}}
	if !srv.matchesStreamFilter(msg, filter2) {
		t.Error("expected match for type 'health'")
	}
}

func TestMatchesStreamFilter_ServiceFilter(t *testing.T) {
	srv := newTestServer(t)

	msg := &StreamMessage{Type: "health", Service: "wotan"}
	filter := StreamFilter{Services: []string{"timeguru", "captain"}}
	if srv.matchesStreamFilter(msg, filter) {
		t.Error("expected no match for service 'wotan'")
	}

	filter2 := StreamFilter{Services: []string{"wotan"}}
	if !srv.matchesStreamFilter(msg, filter2) {
		t.Error("expected match for service 'wotan'")
	}
}

func TestMatchesStreamFilter_EmptyFilter(t *testing.T) {
	srv := newTestServer(t)
	msg := &StreamMessage{Type: "anything", Service: "any"}
	filter := StreamFilter{}
	if !srv.matchesStreamFilter(msg, filter) {
		t.Error("expected match for empty filter (pass all)")
	}
}

func TestMatchesStreamFilter_EmptyService(t *testing.T) {
	srv := newTestServer(t)
	// When msg.Service is empty, service filter should not reject
	msg := &StreamMessage{Type: "health", Service: ""}
	filter := StreamFilter{Services: []string{"wotan"}}
	if !srv.matchesStreamFilter(msg, filter) {
		t.Error("expected match when msg.Service is empty (service filter skipped)")
	}
}

// ---- BroadcastToStream ----

func TestBroadcastToStream(t *testing.T) {
	srv := newTestServer(t)

	ch := make(chan *StreamMessage, 10)
	srv.streamSubsMu.Lock()
	srv.streamSubs[ch] = StreamFilter{} // accept all
	srv.streamSubsMu.Unlock()

	msg := &StreamMessage{
		Type:      "health",
		Service:   "test",
		Timestamp: time.Now(),
		Data:      map[string]string{"status": "ok"},
	}
	srv.broadcastToStream(msg)

	select {
	case got := <-ch:
		if got.Type != "health" {
			t.Errorf("got type %q, want health", got.Type)
		}
	case <-time.After(time.Second):
		t.Fatal("timeout waiting for stream message")
	}

	// Clean up
	srv.streamSubsMu.Lock()
	delete(srv.streamSubs, ch)
	srv.streamSubsMu.Unlock()
}

// ---- TraceBuffer Additional Tests ----

func TestTraceBuffer_RecentEmpty(t *testing.T) {
	buf := NewTraceBuffer(10)
	recent := buf.Recent(5)
	if len(recent) != 0 {
		t.Errorf("expected 0 recent from empty buffer, got %d", len(recent))
	}
}

func TestTraceBuffer_RecentRequestZero(t *testing.T) {
	buf := NewTraceBuffer(10)
	buf.Add(TraceEvent{TraceID: "t1"})
	recent := buf.Recent(0)
	if len(recent) != 0 {
		t.Errorf("expected 0 from Recent(0), got %d", len(recent))
	}
}

// ---- parseTraceTopicEvent Tests ----

func TestParseTraceTopicEvent_PacketTopic(t *testing.T) {
	srv := newTestServer(t)
	now := time.Now()

	te := srv.parseTraceTopicEvent(events.Event{
		Topic:     "traces.packet",
		Timestamp: now,
		Data: map[string]interface{}{
			"trace_id":   "pkt-001",
			"src_ip":     "10.0.0.1",
			"dst_ip":     "10.0.0.2",
			"protocol":   "TCP",
			"packet_len": float64(128),
			"hop_count":  float64(3),
		},
	})
	if te.EventType != "packet" {
		t.Errorf("EventType = %q, want packet", te.EventType)
	}
	if te.TraceID != "pkt-001" {
		t.Errorf("TraceID = %q, want pkt-001", te.TraceID)
	}
	if te.Src != "10.0.0.1" {
		t.Errorf("Src = %q, want 10.0.0.1", te.Src)
	}
	if te.Dst != "10.0.0.2" {
		t.Errorf("Dst = %q, want 10.0.0.2", te.Dst)
	}
	if te.Protocol != "TCP" {
		t.Errorf("Protocol = %q, want TCP", te.Protocol)
	}
	if te.PacketLen != 128 {
		t.Errorf("PacketLen = %d, want 128", te.PacketLen)
	}
	if te.HopCount != 3 {
		t.Errorf("HopCount = %d, want 3", te.HopCount)
	}
}

func TestParseTraceTopicEvent_FlowTopic(t *testing.T) {
	srv := newTestServer(t)
	te := srv.parseTraceTopicEvent(events.Event{
		Topic:     "traces.flow",
		Timestamp: time.Now(),
		Data: map[string]interface{}{
			"trace_id": "flow-001",
			"state":    "ESTABLISHED",
			"rtt_ms":   float64(1.5),
		},
	})
	if te.EventType != "flow" {
		t.Errorf("EventType = %q, want flow", te.EventType)
	}
	if te.FlowState != "ESTABLISHED" {
		t.Errorf("FlowState = %q, want ESTABLISHED", te.FlowState)
	}
	if te.RTTMs != 1.5 {
		t.Errorf("RTTMs = %f, want 1.5", te.RTTMs)
	}
}

func TestParseTraceTopicEvent_LatencyTopic(t *testing.T) {
	srv := newTestServer(t)
	te := srv.parseTraceTopicEvent(events.Event{
		Topic:     "traces.latency",
		Timestamp: time.Now(),
		Data: map[string]interface{}{
			"rtt_ns": float64(500000), // 0.5ms in ns
		},
	})
	if te.EventType != "latency" {
		t.Errorf("EventType = %q, want latency", te.EventType)
	}
	if te.RTTMs < 0.49 || te.RTTMs > 0.51 {
		t.Errorf("RTTMs = %f, want ~0.5", te.RTTMs)
	}
}

func TestParseTraceTopicEvent_CorrelatedWithFlowKey(t *testing.T) {
	srv := newTestServer(t)
	te := srv.parseTraceTopicEvent(events.Event{
		Topic:     "traces.correlated",
		Timestamp: time.Now(),
		Data: map[string]interface{}{
			"trace_id":   "corr-001",
			"flow_state": "SYN_SENT",
			"flow_key": map[string]interface{}{
				"src_addr": "10.0.0.1",
				"dst_addr": "10.0.0.2",
				"src_port": float64(8080),
				"dst_port": float64(9090),
				"protocol": float64(6), // TCP
			},
		},
	})
	if te.EventType != "correlated" {
		t.Errorf("EventType = %q, want correlated", te.EventType)
	}
	if te.Src != "10.0.0.1:8080" {
		t.Errorf("Src = %q, want 10.0.0.1:8080", te.Src)
	}
	if te.Dst != "10.0.0.2:9090" {
		t.Errorf("Dst = %q, want 10.0.0.2:9090", te.Dst)
	}
	if te.Protocol != "TCP" {
		t.Errorf("Protocol = %q, want TCP", te.Protocol)
	}
	if te.FlowState != "SYN_SENT" {
		t.Errorf("FlowState = %q, want SYN_SENT", te.FlowState)
	}
}

func TestParseTraceTopicEvent_UDPProtocol(t *testing.T) {
	srv := newTestServer(t)
	te := srv.parseTraceTopicEvent(events.Event{
		Topic:     "traces.packet",
		Timestamp: time.Now(),
		Data: map[string]interface{}{
			"flow_key": map[string]interface{}{
				"src_addr": "10.0.0.1",
				"dst_addr": "10.0.0.2",
				"protocol": float64(17), // UDP
			},
		},
	})
	if te.Protocol != "UDP" {
		t.Errorf("Protocol = %q, want UDP", te.Protocol)
	}
}

func TestParseTraceTopicEvent_UnknownProtocol(t *testing.T) {
	srv := newTestServer(t)
	te := srv.parseTraceTopicEvent(events.Event{
		Topic:     "traces.packet",
		Timestamp: time.Now(),
		Data: map[string]interface{}{
			"flow_key": map[string]interface{}{
				"src_addr": "10.0.0.1",
				"dst_addr": "10.0.0.2",
				"protocol": float64(132), // SCTP
			},
		},
	})
	if !strings.Contains(te.Protocol, "proto(132)") {
		t.Errorf("Protocol = %q, want proto(132)", te.Protocol)
	}
}

func TestParseTraceTopicEvent_UnknownTopic(t *testing.T) {
	srv := newTestServer(t)
	te := srv.parseTraceTopicEvent(events.Event{
		Topic:     "traces.unknown",
		Timestamp: time.Now(),
		Data:      nil,
	})
	if te.EventType != "unknown" {
		t.Errorf("EventType = %q, want unknown", te.EventType)
	}
	// Should generate a trace ID
	if te.TraceID == "" {
		t.Error("expected generated TraceID")
	}
}

func TestParseTraceTopicEvent_AltSrcDstFields(t *testing.T) {
	srv := newTestServer(t)
	te := srv.parseTraceTopicEvent(events.Event{
		Topic:     "traces.packet",
		Timestamp: time.Now(),
		Data: map[string]interface{}{
			"src": "1.2.3.4",
			"dst": "5.6.7.8",
		},
	})
	if te.Src != "1.2.3.4" {
		t.Errorf("Src = %q, want 1.2.3.4", te.Src)
	}
	if te.Dst != "5.6.7.8" {
		t.Errorf("Dst = %q, want 5.6.7.8", te.Dst)
	}
}

// ---- Getter Methods ----

func TestGetterMethods(t *testing.T) {
	srv := newTestServer(t)

	if srv.GetWebSocketServer() == nil {
		t.Error("GetWebSocketServer returned nil")
	}
	if srv.GetHealthMonitor() == nil {
		t.Error("GetHealthMonitor returned nil")
	}
	if srv.GetEventStreamer() == nil {
		t.Error("GetEventStreamer returned nil")
	}
	if srv.GetTraceBuffer() == nil {
		t.Error("GetTraceBuffer returned nil")
	}
	if srv.GetConfigLoader() == nil {
		t.Error("GetConfigLoader returned nil")
	}
	// Optional fields can be nil
	if srv.GetTraceCollector() != nil {
		t.Error("expected nil TraceCollector")
	}
	if srv.GetHealthAggregator() != nil {
		t.Error("expected nil HealthAggregator")
	}
}

// ---- Setter Methods ----

func TestSetTraceCollector(t *testing.T) {
	srv := newTestServer(t)
	srv.SetTraceCollector(nil)
	if srv.GetTraceCollector() != nil {
		t.Error("expected nil after setting nil")
	}
}

func TestSetHealthAggregator(t *testing.T) {
	srv := newTestServer(t)
	srv.SetHealthAggregator(nil)
	if srv.GetHealthAggregator() != nil {
		t.Error("expected nil after setting nil")
	}
}

func TestRegisterHealthCheck_NoAggregator(t *testing.T) {
	srv := newTestServer(t)
	err := srv.RegisterHealthCheck("dummy")
	if err == nil {
		t.Error("expected error when aggregator is nil")
	}
	if !strings.Contains(err.Error(), "not initialized") {
		t.Errorf("unexpected error: %v", err)
	}
}

// ---- Server Lifecycle ----

func TestServerStartTwice(t *testing.T) {
	srv := newStartedTestServer(t)
	err := srv.Start(context.Background())
	if err == nil {
		t.Error("expected error on second Start")
	}
	if !strings.Contains(err.Error(), "already started") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestServerShutdown(t *testing.T) {
	config := testConfig()
	config.WotanAddr = "localhost:19999"
	srv, err := NewServer(config, testLogger())
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	cancel()

	shutCtx, shutCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer shutCancel()
	if err := srv.Shutdown(shutCtx); err != nil {
		t.Errorf("Shutdown: %v", err)
	}

	// Double shutdown should be safe (shutdownOnce)
	if err := srv.Shutdown(shutCtx); err != nil {
		t.Errorf("second Shutdown: %v", err)
	}
}

// ---- Static file handling ----

func TestHandleStaticIndex_NotFound(t *testing.T) {
	srv := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/nonexistent-page", nil)
	w := httptest.NewRecorder()
	srv.handleStaticIndex(w, req)
	if w.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404", w.Code)
	}
}

// ---- Metrics Summary Endpoint ----

func TestHandleMetricsSummary(t *testing.T) {
	srv := newVMServer(t, &fakeVM{}) // VictoriaMetrics answers, with no data

	w := httptest.NewRecorder()
	srv.handleMetricsSummary(w, httptest.NewRequest(http.MethodPost, "/api/v1/metrics/summary", nil))
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST status = %d, want 405", w.Code)
	}

	w = httptest.NewRecorder()
	srv.handleMetricsSummary(w, httptest.NewRequest(http.MethodGet, "/api/v1/metrics/summary", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v (%s)", err, w.Body.String())
	}
	// With no data in VictoriaMetrics there is no rate: null, which the
	// panel shows as "--", never a fabricated 0.
	for _, k := range []string{"request_rate", "error_rate", "latency_ms", "dashboard_clients", "services_reporting"} {
		if _, ok := body[k]; !ok {
			t.Errorf("missing %q in %s", k, w.Body.String())
		}
	}
	if string(body["request_rate"]) != "null" {
		t.Errorf("request_rate with no data = %s, want null", body["request_rate"])
	}
	if string(body["dashboard_clients"]) != "0" {
		t.Errorf("dashboard_clients = %s, want 0", body["dashboard_clients"])
	}
}
