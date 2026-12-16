// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	ebpfPkg "unheaded/cmd/dashboard-backend/internal/ebpf"
)

// The latency answer says what the collector did not count (ADR-162), and
// claims nothing when VictoriaMetrics cannot say.
func TestLatencySaysWhatWasDropped(t *testing.T) {
	// The names as the collector's own tests have them, not the constants.
	vm := &fakeVM{answers: map[string]string{
		`sum by (operation) (rate(unheaded_latency_events_dropped_total[1m]))`: bySvc("operation", "tcp_send", "12.5"),
		`label_set(sum(rate(trace_collector_latency_probe_events_total{stat="events_dropped"}[1m]) and on (instance) count by (instance) (unheaded_latency_events_read_total)), "operation", "any")`: bySvc("operation", "any", "3"),
		`max by (operation) (unheaded_latency_operation_measured)`: bySvc("operation", "tcp_send", "1", "tcp_accept", "0"),
	}}
	s := newVMServer(t, vm)
	s.ebpfIngestor = ebpfPkg.NewIngestor(ebpfPkg.DefaultIngestorConfig(), nil, nil)
	get := func() map[string]any {
		t.Helper()
		rec := httptest.NewRecorder()
		s.handleLatency(rec, httptest.NewRequest("GET", "/api/v1/latency", nil))
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != 200 || body["percentiles"] == nil {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		return body
	}
	if d, _ := get()["dropped_per_second"].(map[string]any); len(d) != 1 || d["tcp_send"] != 12.5 {
		t.Errorf("dropped: %v", d)
	}
	if l, _ := get()["lost_per_second"].(map[string]any); l["any"] != 3.0 {
		t.Errorf("lost: %v", l)
	}
	if m, _ := get()["measured"].(map[string]any); m["tcp_send"] != 1.0 || m["tcp_accept"] != 0.0 {
		t.Errorf("measured: %v", m)
	}
	vm.down.Store(true)
	if d, said := get()["dropped_per_second"]; said {
		t.Errorf("VictoriaMetrics is down and the answer says %v", d)
	}
}

// A VictoriaMetrics that accepts and never answers does not hold the page up.
func TestLatencyDoesNotWaitForVictoriaMetrics(t *testing.T) {
	s := newVMServer(t, &fakeVM{})
	hang := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	t.Cleanup(hang.Close)
	vm, err := newVMClient(hang.URL)
	if err != nil {
		t.Fatal(err)
	}
	s.vm = vm
	s.ebpfIngestor = ebpfPkg.NewIngestor(ebpfPkg.DefaultIngestorConfig(), nil, nil)
	start, rec := time.Now(), httptest.NewRecorder()
	s.handleLatency(rec, httptest.NewRequest("GET", "/api/v1/latency", nil))
	if d := time.Since(start); rec.Code != 200 || d > 2*time.Second {
		t.Errorf("%d after %s", rec.Code, d)
	}
}
