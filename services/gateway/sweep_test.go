// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/logger"
	"unheaded/services/gateway/config"
	"unheaded/services/gateway/middleware"
)

func sweepGateway(t *testing.T, log *bytes.Buffer, rs ...config.RouteConfig) *Gateway {
	t.Helper()
	cfg := config.DefaultConfig()
	cfg.Auth.Enabled, cfg.Wotan.Enabled = false, false
	cfg.Routes = rs
	gw, err := New(cfg, logger.New(log))
	if err != nil {
		t.Fatal(err)
	}
	return gw
}

// A request's event outlives the request: it was published with the request's
// context, which ends with its handler, so events were lost.
func TestSweepEventOutlivesItsRequest(t *testing.T) {
	gw := sweepGateway(t, &bytes.Buffer{})
	type sent struct {
		err   error
		ends  bool
		event map[string]any
	}
	gone, got := make(chan struct{}), make(chan sent, 1)
	gw.publish = func(ctx context.Context, _ string, payload []byte) error {
		<-gone
		_, ends := ctx.Deadline()
		s := sent{err: ctx.Err(), ends: ends}
		_ = json.Unmarshal(payload, &s.event)
		got <- s
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	r := httptest.NewRequest(http.MethodGet, "/p", nil).WithContext(ctx)
	r.Header.Set(middleware.TraceIDHeader, "abc")
	middleware.NewTracingMiddleware("s").Handler(gw.wotanMiddleware(http.NotFoundHandler())).ServeHTTP(httptest.NewRecorder(), r)
	cancel()
	close(gone)
	if s := <-got; s.err != nil || !s.ends || s.event["path"] != "/p" || s.event["trace_id"] != "abc" {
		t.Errorf("the event: %+v", s)
	}
}

// A bus that hangs holds a bounded number of events; requests go on, and the
// log says once that events are lost.
func TestSweepSlowBusIsBounded(t *testing.T) {
	var log bytes.Buffer
	gw := sweepGateway(t, &log)
	release := make(chan struct{})
	gw.publish = func(context.Context, string, []byte) error { <-release; return nil }
	served := 0
	h := gw.wotanMiddleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { served++ }))
	for range maxPublishing + 10 {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	}
	if served != maxPublishing+10 || len(gw.publishing) != maxPublishing {
		t.Errorf("%d served, %d events under way", served, len(gw.publishing))
	}
	if n := strings.Count(log.String(), "events are dropped"); n != 1 {
		t.Errorf("said %d times that events are dropped", n)
	}
	close(release)
}

// Every route's backend requests are in the scrape, not the first route's
// alone.
func TestSweepEveryRouteIsMeasured(t *testing.T) {
	backend := httptest.NewServer(http.NotFoundHandler())
	defer backend.Close()
	a := config.RouteConfig{Name: "a", PathPrefix: "/a", Backends: []string{backend.URL}, Timeout: 1e10}
	b := a
	b.Name, b.PathPrefix = "b", "/b"
	gw := sweepGateway(t, &bytes.Buffer{}, a, b)
	gw.SetRoutes([]config.RouteConfig{a, b}, &gw.cfg.Circuit)
	var scrape bytes.Buffer
	for _, p := range []string{"/a", "/b"} {
		gw.router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, p, nil))
	}
	if err := gw.metrics.Gather(&scrape); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a", "b"} {
		if !strings.Contains(scrape.String(), `route="`+name+`"`) {
			t.Errorf("route %s is in no metric", name)
		}
	}
}

// The health checker asks after the backends of the routes there are, from the
// start and after a reload: one that failed once was never used again.
func TestSweepFailedBackendRecovers(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer backend.Close()
	route := config.RouteConfig{Name: "a", PathPrefix: "/a", Backends: []string{backend.URL}, HealthCheckURL: "/health"}
	for name, reload := range map[string]bool{"from the start": false, "after a reload": true} {
		t.Run(name, func(t *testing.T) {
			gw := sweepGateway(t, &bytes.Buffer{}, route)
			if reload {
				gw.SetRoutes([]config.RouteConfig{route}, &gw.cfg.Circuit)
			}
			gw.router.GetRoute("a").LoadBalancer.MarkUnhealthy(backend.URL)
			gw.healthChecker.Start()
			defer gw.healthChecker.Stop()
			for end := time.Now().Add(30 * time.Second); len(gw.router.GetRoute("a").LoadBalancer.GetHealthy()) == 0; time.Sleep(10 * time.Millisecond) {
				if time.Now().After(end) {
					t.Fatal("the backend answers and is still marked unhealthy")
				}
			}
		})
	}
}
