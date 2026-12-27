// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package middleware

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/logger"
	"unheaded/pkg/metrics"
	"unheaded/services/gateway/config"
)

// A client that has been idle long enough leaves the limiter's table.
func TestSweepIdleBucketsAreRemoved(t *testing.T) {
	rl := NewRateLimiter(&config.RateLimitConfig{Enabled: true, RequestsPerSec: 1, BurstSize: 5, CleanupPeriod: time.Hour}, logger.New(&bytes.Buffer{}), nil)
	defer rl.Stop()
	for _, ip := range []string{"192.0.2.1", "192.0.2.2"} {
		for range 3 {
			rl.getBucket(ip).Allow()
		}
	}
	b := rl.getBucket("192.0.2.1")
	b.lastRefill = b.lastRefill.Add(-time.Minute)
	rl.cleanupBuckets()
	if _, there := rl.buckets["192.0.2.1"]; there {
		t.Error("a client idle for a minute is still in the table")
	}
	if _, there := rl.buckets["192.0.2.2"]; !there {
		t.Error("a client in the middle of its burst was forgotten")
	}
}

// What a caller sends as an id goes into the logs only when it reads as one.
func TestSweepCallersIDs(t *testing.T) {
	for id, kept := range map[string]bool{
		"4bf92f3577b34da6a3ce929d0e0e4736": true,
		"a-b_c.d:e/f+g=":                   true,
		strings.Repeat("a", 128):           true,
		strings.Repeat("a", 129):           false,
		"a b":                              false,
		"a\"b":                             false,
		"é":                                false,
	} {
		for _, h := range []string{TraceIDHeader, RequestIDHeader} {
			var got string
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			r.Header.Set(h, id)
			NewTracingMiddleware("s").Handler(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = GetTraceID(r.Context()) })).ServeHTTP(httptest.NewRecorder(), r)
			if (got == id) != kept || got == "" {
				t.Errorf("%s %q: the trace is %q", h, id, got)
			}
		}
	}
}

// The log holds neither the query nor the Referer's: codes and tokens travel
// there. A handler that panics is logged and counted as a 500.
func TestSweepRequestLog(t *testing.T) {
	var out, scrape bytes.Buffer
	reg := metrics.NewRegistry()
	m := NewLoggingMiddleware(logger.New(&out), reg)
	r := httptest.NewRequest(http.MethodGet, "/p?code=s3cret-a", nil)
	r.Header.Set("Referer", "https://x.example/q?token=s3cret-b")
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the panic did not go on to the server")
			}
		}()
		m.Handler(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("x") })).ServeHTTP(httptest.NewRecorder(), r)
	}()
	if s := out.String(); strings.Contains(s, "s3cret") || !strings.Contains(s, "https://x.example/q") || !strings.Contains(s, `"status":500`) {
		t.Errorf("the log line: %s", s)
	}
	if err := reg.Gather(&scrape); err != nil || !strings.Contains(scrape.String(), `status="5xx"`) {
		t.Errorf("not counted (%v): %s", err, scrape.String())
	}
}
