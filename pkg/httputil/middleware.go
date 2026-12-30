// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package httputil

import (
	"bufio"
	"context"
	"errors"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"unheaded/pkg/metrics/auto"
	"unheaded/pkg/metrics/prom"
)

// ServiceMetrics holds the HTTP metrics CLAUDE.md requires of every service:
// unheaded_http_requests_total and unheaded_http_request_duration_seconds.
type ServiceMetrics struct {
	RequestsTotal   *prom.CounterVec
	RequestDuration *prom.HistogramVec

	// unknownProxy counts the requests that came through a proxy nobody
	// declared (clientaddr.go, ADR-168 D4), told by proxies.
	unknownProxy prom.Counter
	proxies      Proxies

	// ready is the service's readiness gauge (ready.go). Instrument feeds it.
	ready *Readiness
}

var (
	serviceMetricsMu sync.Mutex
	serviceMetrics   = map[string]*ServiceMetrics{}
)

// NewServiceMetrics returns the standard HTTP metrics for a service,
// registered on the default registry. The registration is process-global, so
// a second call for the same service returns the first one's metrics rather
// than panicking on a duplicate: servers built more than once in a process
// (tests, restarts) share one set of series.
//
// It also registers the service's readiness gauge. When READY_CHECK_INTERVAL
// or READY_CHECK_TIMEOUT cannot be used, or one of the settings that say which
// proxies to believe (ProxiesFromEnv), the service is not started: one line on
// stderr and status 1 (refuseStart in ready.go), before it listens.
func NewServiceMetrics(serviceName string) *ServiceMetrics {
	serviceMetricsMu.Lock()
	defer serviceMetricsMu.Unlock()
	if m, ok := serviceMetrics[serviceName]; ok {
		return m
	}
	ready, err := NewReadiness(serviceName, nil)
	if err != nil {
		refuseStart(serviceName, err) // does not return, but in a test
		ready = nil
	}
	proxies, err := ProxiesFromEnv()
	if err != nil {
		refuseStart(serviceName, err)
	}
	m := &ServiceMetrics{
		// Made here and not at the first such request: increase() does not
		// see the rise that creates a series.
		unknownProxy: unknownProxies.WithLabelValues(serviceName),
		proxies:      proxies,
		RequestsTotal: auto.NewCounterVec(
			prom.CounterOpts{
				Name:        "unheaded_http_requests_total",
				Help:        "Total HTTP requests",
				ConstLabels: prom.Labels{"service": serviceName},
			},
			[]string{"method", "path", "status"},
		),
		RequestDuration: auto.NewHistogramVec(
			prom.HistogramOpts{
				Name:        "unheaded_http_request_duration_seconds",
				Help:        "HTTP request latency",
				ConstLabels: prom.Labels{"service": serviceName},
				Buckets:     prom.LatencyBuckets,
			},
			[]string{"method", "path"},
		),
	}
	m.ready = ready
	serviceMetrics[serviceName] = m
	return m
}

// Instrument records every request that reaches next. mux is only consulted
// for the label: path is the ServeMux pattern the request matches
// ("unmatched" if none), never r.URL.Path, which would let any client mint a
// series per request. next is normally mux wrapped in the service's
// middleware (auth, body limits), so rejections by that middleware are
// counted too.
//
// Every label is bounded: path by the mux's pattern set (RouteLabel), method
// by folding non-standard verbs to "OTHER" (BoundedMethod), status by being a
// numeric code.
//
// From the first request served until the server is shut down, the service's
// readiness gauge asks mux's own GET /ready on a ticker (ready.go). That
// request does not pass here, so it is in neither series.
func (m *ServiceMetrics) Instrument(mux *http.ServeMux, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.ready.watch(mux, r)
		start := time.Now()
		path := RouteLabel(mux, r)
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		r = countUnknownProxy(r, m.proxies, m.unknownProxy)

		defer rec.over(func() {
			method := BoundedMethod(r.Method)
			m.RequestsTotal.WithLabelValues(method, path, strconv.Itoa(rec.status)).Inc()
			m.RequestDuration.WithLabelValues(method, path).Observe(time.Since(start).Seconds())
		})
		next.ServeHTTP(rec, r)
		rec.returned = true
	})
}

var unknownProxies = auto.NewCounterVec(prom.CounterOpts{
	Name: "unheaded_http_unknown_proxy_requests_total",
	Help: "Requests with a forwarding header from a peer that HTTP_TRUSTED_PROXIES does not name, one that cannot be read, or one from a client of a named proxy that was itself a proxy",
}, []string{"service"})

type proxyCountedKey struct{}

// countUnknownProxy counts r if it came through a proxy this host does not
// know, and marks what it returns, so that a request that passes two of these
// is counted once.
func countUnknownProxy(r *http.Request, proxies Proxies, c prom.Counter) *http.Request {
	if !ClientAddr(r, proxies).ThroughUnknownProxy() || r.Context().Value(proxyCountedKey{}) != nil {
		return r
	}
	c.Inc()
	return r.WithContext(context.WithValue(r.Context(), proxyCountedKey{}, true))
}

// CountUnknownProxies counts as Instrument does, for a server that does not
// pass it. The auth chain (pkg/auth) is one of these already.
func CountUnknownProxies(serviceName string, proxies Proxies, next http.Handler) http.Handler {
	c := unknownProxies.WithLabelValues(serviceName) // here and not at the first such request: see NewServiceMetrics
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, countUnknownProxy(r, proxies, c))
	})
}

// RouteLabel is the ServeMux pattern that serves r, as a metric label, or
// "unmatched". A CONNECT is always unmatched: for one of those alone, and
// before any authentication, ServeMux.Handler gives the caller's own path
// back as the pattern when it would redirect /tree to /tree/. No service here
// has a route meant for CONNECT.
func RouteLabel(mux *http.ServeMux, r *http.Request) string {
	if r.Method == http.MethodConnect {
		return "unmatched"
	}
	if _, pattern := mux.Handler(r); pattern != "" {
		return pattern
	}
	return "unmatched"
}

// BoundedMethod is the method as a metric label: one of HTTP's own, or OTHER.
// The word on the wire is the caller's to choose, before any authentication,
// and a label for each would be series kept for ever.
func BoundedMethod(m string) string {
	switch m {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut,
		http.MethodPatch, http.MethodDelete, http.MethodOptions:
		return m
	}
	return "OTHER"
}

// statusRecorder captures the status code while keeping the interfaces
// handlers assert directly: websockets hijack and streams flush.
type statusRecorder struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
	returned    bool // the handler came back; false in over: it panicked
}

// over runs say once the request is over, deferred: a handler that panicked
// has answered too, with 500 where it had written nothing. The panic goes on to
// net/http, which logs it and drops the connection.
func (r *statusRecorder) over(say func()) {
	if !r.returned && !r.wroteHeader {
		r.status = http.StatusInternalServerError
	}
	say()
}

func (r *statusRecorder) WriteHeader(code int) {
	// 100 to 199 but 101 come before the answer and are not it.
	if !r.wroteHeader && (code >= http.StatusOK || code == http.StatusSwitchingProtocols) {
		r.status = code
		r.wroteHeader = true
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	r.wroteHeader = true
	return r.ResponseWriter.Write(b)
}

func (r *statusRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		r.wroteHeader = true
		f.Flush()
	}
}

// Hijack records 101: a hijacked connection is a protocol switch, and the
// handler writes its status line to the raw conn, where this cannot see it.
func (r *statusRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hj, ok := r.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("underlying ResponseWriter does not support hijacking")
	}
	conn, rw, err := hj.Hijack()
	if err == nil {
		r.status = http.StatusSwitchingProtocols
		r.wroteHeader = true
	}
	return conn, rw, err
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }
