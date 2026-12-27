// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package middleware

import (
	"bufio"
	"net"
	"net/http"
	"strings"
	"time"

	"unheaded/pkg/httputil"
	"unheaded/pkg/logger"
	"unheaded/pkg/metrics"
)

// responseWriter wraps http.ResponseWriter to capture status and size.
type responseWriter struct {
	http.ResponseWriter
	status      int
	size        int
	wroteHeader bool
}

func newResponseWriter(w http.ResponseWriter) *responseWriter {
	return &responseWriter{
		ResponseWriter: w,
		status:         http.StatusOK,
	}
}

func (rw *responseWriter) WriteHeader(status int) {
	if rw.wroteHeader {
		return
	}
	rw.status = status
	rw.wroteHeader = true
	rw.ResponseWriter.WriteHeader(status)
}

func (rw *responseWriter) Write(b []byte) (int, error) {
	if !rw.wroteHeader {
		rw.WriteHeader(http.StatusOK)
	}
	n, err := rw.ResponseWriter.Write(b)
	rw.size += n
	return n, err
}

// Hijack implements the http.Hijacker interface.
func (rw *responseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if hj, ok := rw.ResponseWriter.(http.Hijacker); ok {
		return hj.Hijack()
	}
	return nil, nil, http.ErrNotSupported
}

// Flush implements the http.Flusher interface.
func (rw *responseWriter) Flush() {
	if f, ok := rw.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// LoggingMiddleware logs HTTP requests.
type LoggingMiddleware struct {
	log              *logger.Logger
	metrics          *metrics.Registry
	requestsCounter  *metrics.CounterVec
	durationHist     *metrics.HistogramVec
	responseSizeHist *metrics.HistogramVec
	trustedProxies   map[string]bool
	routeLabel       func(*http.Request) string
}

// SetRouteLabel names the route that serves a request, as the path label
// of the request metrics; "" means no route. Without one every request is
// "unmatched". The caller's own path was the label before: a series for each
// path ever asked for, kept for ever (review X-03). Call it before serving.
func (m *LoggingMiddleware) SetRouteLabel(fn func(*http.Request) string) {
	m.routeLabel = fn
}

// pathLabel is the route serving r, or "unmatched".
func (m *LoggingMiddleware) pathLabel(r *http.Request) string {
	if m.routeLabel != nil {
		if l := m.routeLabel(r); l != "" {
			return l
		}
	}
	return "unmatched"
}

// SetTrustedProxies names the peers whose forwarding headers are believed.
// With none the direct peer is logged. Call it before serving.
func (m *LoggingMiddleware) SetTrustedProxies(addrs []string) {
	m.trustedProxies = TrustedProxySet(addrs)
}

// NewLoggingMiddleware creates a new logging middleware.
func NewLoggingMiddleware(log *logger.Logger, metricsReg *metrics.Registry) *LoggingMiddleware {
	labelNames := []string{"method", "path", "status"}

	requestsCounter := metrics.NewCounterVec(
		"gateway_requests_total",
		"Total number of HTTP requests",
		nil,
		labelNames,
	)

	durationHist := metrics.NewHistogramVec(
		metrics.HistogramOpts{
			Name:    "gateway_request_duration_seconds",
			Help:    "HTTP request duration in seconds",
			Buckets: metrics.DefaultBuckets,
		},
		labelNames,
	)

	responseSizeHist := metrics.NewHistogramVec(
		metrics.HistogramOpts{
			Name:    "gateway_response_size_bytes",
			Help:    "HTTP response size in bytes",
			Buckets: metrics.ExponentialBuckets(100, 10, 6),
		},
		labelNames,
	)

	if metricsReg != nil {
		_ = metricsReg.Register(requestsCounter)
		_ = metricsReg.Register(durationHist)
		_ = metricsReg.Register(responseSizeHist)
	}

	return &LoggingMiddleware{
		log:              log,
		metrics:          metricsReg,
		requestsCounter:  requestsCounter,
		durationHist:     durationHist,
		responseSizeHist: responseSizeHist,
	}
}

// Handler returns the middleware handler.
func (m *LoggingMiddleware) Handler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()

		// Get trace ID from context
		traceID := GetTraceID(r.Context())

		// Wrap response writer to capture status and size
		rw := newResponseWriter(w)

		// A panic (an answer that broke off, too) goes on to the server, and
		// is logged and counted on its way.
		returned := false
		defer func() {
			if !returned && !rw.wroteHeader {
				rw.status = http.StatusInternalServerError
			}
			m.record(r, rw, traceID, time.Since(start))
		}()
		next.ServeHTTP(rw, r)
		returned = true
	})
}

// record logs and counts one request. The query and the Referer's are left
// out: tokens and codes travel there.
func (m *LoggingMiddleware) record(r *http.Request, rw *responseWriter, traceID string, duration time.Duration) {

	// Get client IP
	clientIP := ClientIP(r, m.trustedProxies)

	referer, _, _ := strings.Cut(r.Referer(), "?")

	// Log the request
	m.log.Info().
		Str("method", r.Method).
		Str("path", r.URL.Path).
		Int("status", rw.status).
		Int("size", rw.size).
		Int64("duration_ms", duration.Milliseconds()).
		Str("client_ip", clientIP).
		Str("user_agent", r.UserAgent()).
		Str("trace_id", traceID).
		Str("referer", referer).
		Str("protocol", r.Proto).
		Msg("HTTP request")

	// Record metrics
	if m.metrics != nil {
		labels := metrics.Labels{
			"method": httputil.BoundedMethod(r.Method),
			"path":   m.pathLabel(r),
			"status": statusCodeClass(rw.status),
		}

		m.requestsCounter.WithLabels(labels).Inc()
		m.durationHist.WithLabels(labels).Observe(duration.Seconds())
		m.responseSizeHist.WithLabels(labels).Observe(float64(rw.size))
	}
}

// statusCodeClass returns the status code class (2xx, 3xx, etc.).
func statusCodeClass(code int) string {
	switch {
	case code >= 200 && code < 300:
		return "2xx"
	case code >= 300 && code < 400:
		return "3xx"
	case code >= 400 && code < 500:
		return "4xx"
	case code >= 500:
		return "5xx"
	default:
		return "unknown"
	}
}
