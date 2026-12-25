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

// The gauge tells vor from the model (S-MONITOR-MONITORS, registry review
// M1): with the model away, which is its normal state, /ready is 503 and the
// gauge is 1; with vor away it is 0.
func TestReadinessGaugeIsVorAlone(t *testing.T) {
	t.Setenv(httputil.EnvReadyCheckInterval, "10ms")
	var vorUp atomic.Bool
	vorUp.Store(true)
	vor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if !vorUp.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer vor.Close()
	rt := newReadyTracker(&http.Client{}, vor.URL, "http://127.0.0.1:1") // no model listens
	rt.ttl = time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := watchReady(ctx, rt); err != nil {
		t.Fatal(err)
	}
	wait := func(want string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			rec := httptest.NewRecorder()
			prom.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
			if strings.Contains(rec.Body.String(), want) {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("/metrics never had %s", want)
	}
	wait(`unheaded_service_ready{service="zhen-agentd"} 1`)
	if st := rt.Status(context.Background()); st.Ready || !st.Vor || st.Llama {
		t.Fatalf("the fixture is not vor up, model away: %+v", st)
	}

	vorUp.Store(false)
	wait(`unheaded_service_ready{service="zhen-agentd"} 0`)
	vorUp.Store(true)
	wait(`unheaded_service_ready{service="zhen-agentd"} 1`)
}
