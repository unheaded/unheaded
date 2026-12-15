// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package server

import (
	"encoding/json"
	"net/http/httptest"
	"testing"

	ebpfPkg "unheaded/cmd/dashboard-backend/internal/ebpf"
)

// The latency answer says what the collector did not count (ADR-162), and
// claims nothing when VictoriaMetrics cannot say.
func TestLatencySaysWhatWasDropped(t *testing.T) {
	vm := &fakeVM{answers: map[string]string{qLatencyDropped: bySvc("operation", "tcp_send", "12.5")}}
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
	vm.down.Store(true)
	if d, said := get()["dropped_per_second"]; said {
		t.Errorf("VictoriaMetrics is down and the answer says %v", d)
	}
}
