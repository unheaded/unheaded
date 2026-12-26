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

	"unheaded/pkg/health"
	"unheaded/pkg/httputil"
)

// countingAkira has made as many sweeps as it is told.
type countingAkira struct{ n *atomic.Uint64 }

func (c countingAkira) Sweeps() uint64                     { return c.n.Load() }
func (countingAkira) LastSweep() time.Time                 { return time.Now() }
func (countingAkira) GetStates() map[string]health.Verdict { return map[string]health.Verdict{} }

// Akira is outside the shared middleware (S-MONITOR-MONITORS preflight H4),
// so it starts its own readiness gauge: what its /ready answers, on the
// /metrics page it already serves.
func TestReadinessGaugeOnMetrics(t *testing.T) {
	t.Setenv(httputil.EnvReadyCheckInterval, "1s")
	var sweeps atomic.Uint64
	mux := apiMux(countingAkira{&sweeps}, "west")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := watchReady(ctx, mux); err != nil {
		t.Fatal(err)
	}
	page := func() string {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		return rec.Body.String()
	}
	wait := func(want string) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if strings.Contains(page(), want) {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("/metrics never had %s", want)
	}
	wait(`unheaded_service_ready{service="akira"} 0`) // no sweep yet: /ready is 503
	sweeps.Store(1)
	wait(`unheaded_service_ready{service="akira"} 1`)
	if !strings.Contains(page(), `unheaded_service_ready_checked_timestamp_seconds{service="akira"} `) {
		t.Error("no checked-at series beside the gauge")
	}
}
