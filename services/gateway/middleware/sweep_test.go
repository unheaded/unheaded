// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package middleware

import (
	"bytes"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"unheaded/pkg/logger"
	"unheaded/pkg/metrics"
	"unheaded/services/gateway/config"
)

func newLimiter(rate float64, burst, clients int, reg *metrics.Registry) *RateLimiter {
	return NewRateLimiter(&config.RateLimitConfig{Enabled: true, RequestsPerSec: rate, BurstSize: burst, CleanupPeriod: 24 * time.Hour, MaxClients: clients}, logger.New(&bytes.Buffer{}), reg)
}

// ask is one request of ip and whether it was let through.
func ask(rl *RateLimiter, ip string) bool {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = net.JoinHostPort(ip, "1234")
	w := httptest.NewRecorder()
	rl.Handler(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(w, r)
	return w.Code == http.StatusOK
}

// A client that has been idle long enough leaves the limiter's table.
func TestSweepIdleBucketsAreRemoved(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rl := newLimiter(1, 5, 0, nil)
		defer rl.Stop()
		for range 3 {
			ask(rl, "192.0.2.1")
		}
		time.Sleep(2 * time.Second)
		for range 3 {
			ask(rl, "192.0.2.2")
		}
		time.Sleep(time.Second)
		rl.cleanupBuckets()
		if _, there := rl.buckets["192.0.2.1"]; there {
			t.Error("a client idle long enough is still in the table")
		}
		if _, there := rl.buckets["192.0.2.2"]; !there || len(rl.queue) != 1 {
			t.Error("a client in the middle of its burst was forgotten")
		}
	})
}

// A flood of new addresses neither grows the table nor frees a client that is
// over its limit; those without a place share one bucket.
func TestLimiterTableIsBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reg := metrics.NewRegistry()
		rl := newLimiter(1, 3, 10, reg)
		defer rl.Stop()
		const greedy = "192.0.2.1"
		for range 3 {
			ask(rl, greedy)
		}
		through := 0
		for i := range 1000 { // each from a /64 of its own: one /64 is one client (ADR-168 D3)
			if ask(rl, fmt.Sprintf("2001:db8:0:%x::1", i+1)) {
				through++
			}
		}
		if n := len(rl.buckets); n != 10 || len(rl.queue) != n {
			t.Errorf("%d clients in the table, %d in the queue, want 10", n, len(rl.queue))
		}
		if through != 9+3 { // nine places, then one burst for all the others
			t.Errorf("%d of the flood were let through, want 12", through)
		}
		if ask(rl, greedy) {
			t.Error("the flood gave a client over its limit a fresh burst")
		}
		var scrape bytes.Buffer
		if err := reg.Gather(&scrape); err != nil || !strings.Contains(scrape.String(), "gateway_rate_limit_untracked_total 991") {
			t.Errorf("the requests without a place are not counted (%v): %s", err, scrape.String())
		}
	})
}

// At the bound the client whose bucket is full makes room, whatever the order
// they came in, and one still in its burst keeps what it has used.
func TestLimiterRoomIsMadeByIdleClients(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rl := newLimiter(1, 3, 3, nil)
		defer rl.Stop()
		ask(rl, "192.0.2.1")
		ask(rl, "192.0.2.2")
		ask(rl, "192.0.2.3")
		time.Sleep(time.Second) // all three are full again
		for range 3 {
			ask(rl, "192.0.2.1") // the oldest, busy again
		}
		ask(rl, "192.0.2.3")
		if !ask(rl, "192.0.2.4") {
			t.Error("a new client was refused though an idle one could go")
		}
		for ip, want := range map[string]bool{"192.0.2.1": true, "192.0.2.2": false, "192.0.2.3": true, "192.0.2.4": true} {
			if _, there := rl.buckets[ip]; there != want {
				t.Errorf("%s in the table: %v, want %v", ip, there, want)
			}
		}
		if ask(rl, "192.0.2.1") {
			t.Error("a client over its limit was let through")
		}
	})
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
