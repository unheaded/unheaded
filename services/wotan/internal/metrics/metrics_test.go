// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package metrics

import (
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/metrics/prom"
)

// testMetrics is initialized once to avoid duplicate Prometheus registration panics.
var testMetrics *Metrics

func TestMain(m *testing.M) {
	testMetrics = Initialize("test_wotan")
	m.Run()
}

func TestInitialize_SetsDefault(t *testing.T) {
	if testMetrics == nil || Get() != testMetrics {
		t.Fatalf("Get() = %p, want what Initialize returned (%p)", Get(), testMetrics)
	}
	if StreamsActive != testMetrics.StreamsActive || StreamErrors != testMetrics.StreamErrors || StreamMessagesSent != testMetrics.StreamMessagesSent {
		t.Error("the package's stream metrics are not those of the default")
	}
}

// The status label is the status class ("2xx", "4xx"). It was built with
// string(rune(code/100)), which is the control character U+0002, not "2":
// east exported status="\x02xx" on every request, so a query for
// status="2xx" or status="5xx" matched nothing.
func TestRecordHTTPRequest_StatusClassLabel(t *testing.T) {
	testMetrics.RecordHTTPRequest("GET", "/status-class", 204, time.Millisecond)
	testMetrics.RecordHTTPRequest("GET", "/status-class", 503, time.Millisecond)

	rec := httptest.NewRecorder()
	prom.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	body, _ := io.ReadAll(rec.Body)

	var lines []string
	for _, l := range strings.Split(string(body), "\n") {
		if strings.HasPrefix(l, "test_wotan_http_requests_total{") && strings.Contains(l, `path="/status-class"`) {
			lines = append(lines, l)
		}
	}
	for _, want := range []string{`status="2xx"`, `status="5xx"`} {
		found := false
		for _, l := range lines {
			if strings.Contains(l, want) {
				found = true
			}
		}
		if !found {
			t.Errorf("no series with %s; got %q", want, lines)
		}
	}
}

// Each Record call moves its own series and no other.
func TestRecord(t *testing.T) {
	m := testMetrics
	type series interface{ Value() float64 }
	all := map[string]series{
		"created":      m.MessagesCreated.WithLabelValues("r"),
		"wrapped":      m.RoomBufferWrapped.WithLabelValues("r"),
		"deleted":      m.MessagesDeleted.WithLabelValues("r"),
		"deleteFailed": m.MessageDeleteFailed.WithLabelValues("r", "not_found"),
		"size":         m.RoomBufferSize.WithLabelValues("r"),
		"usage":        m.RoomBufferUsage.WithLabelValues("r"),
		"bytes":        m.RoomBufferBytes.WithLabelValues("r"),
		"active":       m.StreamsActive.WithLabelValues("r"),
		"streams":      m.StreamsTotal.WithLabelValues("r"),
		"sent":         m.StreamMessagesSent.WithLabelValues("r", "created"),
		"errors":       m.StreamErrors.WithLabelValues("r", "send_failed"),
	}
	want := map[string]float64{}
	for _, step := range []struct {
		name string
		do   func()
		adds map[string]float64
	}{
		{"a message", func() { m.RecordMessageCreated("r", false) }, map[string]float64{"created": 1}},
		{"one that overwrites", func() { m.RecordMessageCreated("r", true) }, map[string]float64{"created": 1, "wrapped": 1}},
		{"a deletion", func() { m.RecordMessageDeleted("r", true, "") }, map[string]float64{"deleted": 1}},
		{"a failed deletion", func() { m.RecordMessageDeleted("r", false, "not_found") }, map[string]float64{"deleteFailed": 1}},
		{"the buffer", func() { m.UpdateRoomBufferMetrics("r", 1024, 512, 4096) }, map[string]float64{"size": 1024, "usage": 512, "bytes": 4096}},
		{"a stream", func() { m.RecordStreamCreated("r") }, map[string]float64{"active": 1, "streams": 1}},
		{"its end", func() { m.RecordStreamClosed("r") }, map[string]float64{"active": -1}},
		{"an event", func() { m.RecordStreamMessage("r", "created") }, map[string]float64{"sent": 1}},
		{"a stream error", func() { m.RecordStreamError("r", "send_failed") }, map[string]float64{"errors": 1}},
	} {
		step.do()
		for k, v := range step.adds {
			want[k] += v
		}
		for k, s := range all {
			if s.Value() != want[k] {
				t.Errorf("after %s: %s = %v, want %v", step.name, k, s.Value(), want[k])
			}
		}
	}
}
