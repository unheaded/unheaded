// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"unheaded/pkg/httputil"
	"unheaded/pkg/metrics/prom"
)

// The collector is outside the shared middleware (S-MONITOR-MONITORS
// preflight H4): it starts its own readiness gauge, which is what its /ready
// answers, on the /metrics page it already serves.
func TestReadinessGaugeOnMetrics(t *testing.T) {
	t.Setenv(httputil.EnvReadyCheckInterval, "10ms")
	state := NewCollectorState()
	mux := http.NewServeMux()
	mux.Handle("/ready", &ReadyHandler{State: state})
	mux.Handle("/metrics", prom.Handler())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := watchReady(ctx, mux); err != nil {
		t.Fatal(err)
	}
	wait := func(want string) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
			if strings.Contains(rec.Body.String(), want) {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("/metrics never had %s", want)
	}
	wait(`unheaded_service_ready{service="trace-collector"} 0`) // no event yet: /ready is 503
	atomic.AddUint64(&state.EventsProcessed, 1)
	wait(`unheaded_service_ready{service="trace-collector"} 1`)
}
