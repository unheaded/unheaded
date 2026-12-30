// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

// Package proxy provides reverse proxy functionality for the API Gateway.
package proxy

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"unheaded/pkg/httputil"
	"unheaded/pkg/logger"
	"unheaded/pkg/metrics"
	"unheaded/services/gateway/config"
	"unheaded/services/gateway/middleware"
)

// ReverseProxy handles proxying requests to backend services.
type ReverseProxy struct {
	cfg             *config.RouteConfig
	log             *logger.Logger
	requestDuration *metrics.HistogramVec
	requestsTotal   *metrics.CounterVec
	loadBalancer    LoadBalancer
	circuitBreaker  *CircuitBreaker
	transport       http.RoundTripper
	bufferPool      sync.Pool
	trustedProxies  *httputil.Proxies
}

// SetTrustedProxies names the peers whose forwarding headers are believed.
// Call it before serving.
func (p *ReverseProxy) SetTrustedProxies(addrs []string) {
	p.trustedProxies = middleware.TrustedProxySet(addrs)
}

// SetProxies is SetTrustedProxies with every setting there is.
func (p *ReverseProxy) SetProxies(trusted httputil.Proxies) { p.trustedProxies = &trusted }

// NewReverseProxy creates a new reverse proxy.
func NewReverseProxy(
	cfg *config.RouteConfig,
	log *logger.Logger,
	metricsReg *metrics.Registry,
	lb LoadBalancer,
	cb *CircuitBreaker,
) *ReverseProxy {
	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   30 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   10,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		ResponseHeaderTimeout: cfg.Timeout,
	}

	p := &ReverseProxy{
		cfg:            cfg,
		log:            log,
		loadBalancer:   lb,
		circuitBreaker: cb,
		transport:      transport,
		bufferPool: sync.Pool{
			New: func() interface{} {
				buf := make([]byte, 32*1024)
				return &buf
			},
		},
	}
	p.SetMetrics(NewMetrics(metricsReg))
	return p
}

// Metrics are the backend request metrics. The proxies of one registry share
// one: a registry refuses a second collector of the same name, and the routes
// after the first were in no scrape.
type Metrics struct {
	requestDuration *metrics.HistogramVec
	requestsTotal   *metrics.CounterVec
}

// SetMetrics makes p count into m. Call it before serving.
func (p *ReverseProxy) SetMetrics(m *Metrics) {
	p.requestDuration, p.requestsTotal = m.requestDuration, m.requestsTotal
}

// NewMetrics makes the backend request metrics and registers them; reg may
// be nil.
func NewMetrics(reg *metrics.Registry) *Metrics {
	labelNames := []string{"route", "backend", "method", "status"}
	requestDuration := metrics.NewHistogramVec(
		metrics.HistogramOpts{
			Name:    "gateway_backend_request_duration_seconds",
			Help:    "Backend request duration in seconds",
			Buckets: metrics.DefaultBuckets,
		},
		labelNames,
	)
	requestsTotal := metrics.NewCounterVec(
		"gateway_backend_requests_total",
		"Total number of backend requests",
		nil,
		labelNames,
	)

	if reg != nil {
		_ = reg.Register(requestDuration)
		_ = reg.Register(requestsTotal)
	}
	return &Metrics{requestDuration: requestDuration, requestsTotal: requestsTotal}
}

// errClientGone is a request that ended because its client did: nothing the
// backend is to blame for.
var errClientGone = errors.New("the client went away")

// brokenOff is an answer that failed after it had begun: a second one cannot
// follow it.
type brokenOff struct{ error }

func (b brokenOff) Unwrap() error { return b.error }

// repeatable reports whether r may be sent twice: it changes nothing the
// second time, and has no body, which the first attempt read.
func repeatable(r *http.Request) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace, http.MethodPut, http.MethodDelete:
		return r.Body == nil || r.Body == http.NoBody || r.ContentLength == 0
	}
	return false
}

// release tells a load balancer that counts connections that one has ended.
func (p *ReverseProxy) release(backend string) {
	if lb, ok := p.loadBalancer.(interface{ ReleaseConnection(string) }); ok {
		lb.ReleaseConnection(backend)
	}
}

// ServeHTTP handles the proxy request.
func (p *ReverseProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	traceID := middleware.GetTraceID(ctx)

	// Get backend from load balancer
	backend, err := p.loadBalancer.Next()
	if err != nil {
		p.log.Error().
			Str("route", p.cfg.Name).
			Str("trace_id", traceID).
			Str("error", err.Error()).
			Msg("No available backends")
		writeProxyError(w, "Service unavailable", http.StatusServiceUnavailable)
		return
	}

	// Check circuit breaker
	if p.circuitBreaker != nil && !p.circuitBreaker.Allow() {
		p.log.Warn().
			Str("route", p.cfg.Name).
			Str("backend", backend).
			Str("trace_id", traceID).
			Msg("Circuit breaker open")
		p.release(backend)
		writeProxyError(w, "Service temporarily unavailable", http.StatusServiceUnavailable)
		return
	}

	// Proxy the request with retry logic
	var lastErr error
	for attempt := 0; attempt <= p.cfg.RetryCount; attempt++ {
		if attempt > 0 {
			// Wait before retry
			select {
			case <-time.After(p.cfg.RetryDelay):
			case <-ctx.Done():
				return
			}

			// Get a potentially different backend for retry
			backend, err = p.loadBalancer.Next()
			if err != nil {
				lastErr = err
				continue
			}
		}

		err = func() error {
			defer p.release(backend)
			return p.proxyRequest(w, r, backend)
		}()
		if err == nil {
			// Success - record to circuit breaker
			if p.circuitBreaker != nil {
				p.circuitBreaker.RecordSuccess()
			}
			return
		}
		var begun brokenOff
		cut := errors.As(err, &begun)
		if errors.Is(err, errClientGone) {
			if p.circuitBreaker != nil {
				p.circuitBreaker.RecordCanceled()
			}
			if cut {
				panic(http.ErrAbortHandler)
			}
			return
		}

		lastErr = err
		p.log.Warn().
			Str("route", p.cfg.Name).
			Str("backend", backend).
			Int("attempt", attempt+1).
			Str("trace_id", traceID).
			Str("error", err.Error()).
			Msg("Proxy request failed")

		// Record failure to circuit breaker
		if p.circuitBreaker != nil {
			p.circuitBreaker.RecordFailure()
		}

		// Only a health check makes it healthy again: without one a single
		// failure took a backend out until the gateway was restarted.
		if p.cfg.HealthCheckURL != "" {
			p.loadBalancer.MarkUnhealthy(backend)
		}
		if cut {
			// The client must not take what it has for the whole answer.
			panic(http.ErrAbortHandler)
		}
		if !repeatable(r) {
			break
		}
	}

	// All retries exhausted
	p.log.Error().
		Str("route", p.cfg.Name).
		Str("trace_id", traceID).
		Str("error", lastErr.Error()).
		Msg("All retries exhausted")
	writeProxyError(w, "Backend service error", http.StatusBadGateway)
}

// proxyRequest performs the actual proxy operation.
func (p *ReverseProxy) proxyRequest(w http.ResponseWriter, r *http.Request, backend string) error {
	ctx := r.Context()
	traceID := middleware.GetTraceID(ctx)

	// Build target URL
	targetURL, err := p.buildTargetURL(r, backend)
	if err != nil {
		return err
	}

	// Create outgoing request
	outReq, err := http.NewRequestWithContext(ctx, r.Method, targetURL.String(), r.Body)
	if err != nil {
		return err
	}

	// Copy headers
	copyHeaders(outReq.Header, r.Header)
	dropForwardingHeaders(outReq.Header)

	// Add proxy headers
	clientIP := middleware.ClientIP(r, p.trustedProxies)
	outReq.Header.Set("X-Forwarded-For", clientIP)
	outReq.Header.Set("X-Forwarded-Host", r.Host)
	outReq.Header.Set("X-Forwarded-Proto", getScheme(r, p.trustedProxies))
	outReq.Header.Set("X-Real-IP", clientIP)

	// Inject tracing headers
	middleware.InjectHeaders(ctx, outReq.Header)

	// Set timeout
	timeoutCtx, cancel := context.WithTimeout(ctx, p.cfg.Timeout)
	defer cancel()
	outReq = outReq.WithContext(timeoutCtx)

	// Record start time for metrics
	start := time.Now()

	// Make the request
	resp, err := p.transport.RoundTrip(outReq)
	if err != nil {
		if ctx.Err() != nil {
			return errClientGone
		}
		return err
	}
	defer resp.Body.Close()

	// Record metrics
	duration := time.Since(start)
	if p.requestDuration != nil && p.requestsTotal != nil {
		labels := metrics.Labels{
			"route":   p.cfg.Name,
			"backend": backend,
			"method":  httputil.BoundedMethod(r.Method),
			"status":  statusCodeClass(resp.StatusCode),
		}
		p.requestDuration.WithLabels(labels).Observe(duration.Seconds())
		p.requestsTotal.WithLabels(labels).Inc()
	}

	p.log.Debug().
		Str("route", p.cfg.Name).
		Str("backend", backend).
		Int("status", resp.StatusCode).
		Str("status_class", httputil.StatusClass(resp.StatusCode)).
		Int64("duration_ms", duration.Milliseconds()).
		Str("trace_id", traceID).
		Msg("Backend request completed")

	// Copy response headers
	copyHeaders(w.Header(), resp.Header)

	// Set trace ID in response
	w.Header().Set(middleware.TraceIDHeader, traceID)

	// Write status code
	w.WriteHeader(resp.StatusCode)

	// Copy response body
	bufp, _ := p.bufferPool.Get().(*[]byte)
	defer p.bufferPool.Put(bufp)
	body := &readError{r: resp.Body}
	if _, err = io.CopyBuffer(w, body, *bufp); err == nil {
		return nil
	}
	if body.err == nil || ctx.Err() != nil {
		return brokenOff{errClientGone}
	}
	return brokenOff{err}
}

// readError keeps the error a read ended with, to tell a backend that broke
// off from a client that did.
type readError struct {
	r   io.Reader
	err error
}

func (e *readError) Read(b []byte) (int, error) {
	n, err := e.r.Read(b)
	if err != nil && err != io.EOF {
		e.err = err
	}
	return n, err
}

// buildTargetURL builds the target URL for the backend.
func (p *ReverseProxy) buildTargetURL(r *http.Request, backend string) (*url.URL, error) {
	targetURL, err := url.Parse(backend)
	if err != nil {
		return nil, err
	}

	// Determine the path
	path := r.URL.Path
	if p.cfg.StripPrefix && strings.HasPrefix(path, p.cfg.PathPrefix) {
		path = strings.TrimPrefix(path, p.cfg.PathPrefix)
		if path == "" || path[0] != '/' {
			path = "/" + path
		}
	}

	targetURL.Path = singleJoiningSlash(targetURL.Path, path)
	targetURL.RawQuery = r.URL.RawQuery

	return targetURL, nil
}

// singleJoiningSlash joins two paths with a single slash.
func singleJoiningSlash(a, b string) string {
	aslash := strings.HasSuffix(a, "/")
	bslash := strings.HasPrefix(b, "/")
	switch {
	case aslash && bslash:
		return a + b[1:]
	case !aslash && !bslash:
		return a + "/" + b
	}
	return a + b
}

// dropForwardingHeaders removes every forwarding header the client sent, so
// what a backend hears about the client is only what the gateway states.
func dropForwardingHeaders(h http.Header) {
	for k := range h {
		if k == "Forwarded" || strings.HasPrefix(k, "X-Forwarded-") {
			delete(h, k)
		}
	}
}

// copyHeaders copies the end-to-end headers of src to dst. The others are for
// the next hop alone: the known ones, and those Connection names (RFC 9110,
// section 7.6.1). Only src loses a header by its Connection, so what the
// gateway itself sets on dst, before or after, stands.
func copyHeaders(dst, src http.Header) {
	named := make(map[string]bool)
	for _, v := range src.Values("Connection") {
		for _, name := range strings.Split(v, ",") {
			named[http.CanonicalHeaderKey(strings.TrimSpace(name))] = true
		}
	}
	for k, vv := range src {
		if hopByHopHeaders[k] || named[k] {
			continue
		}
		for _, v := range vv {
			dst.Add(k, v)
		}
	}
}

// hopByHopHeaders are never passed on, named in Connection or not.
var hopByHopHeaders = map[string]bool{
	"Connection":          true,
	"Proxy-Connection":    true,
	"Keep-Alive":          true,
	"Proxy-Authenticate":  true,
	"Proxy-Authorization": true,
	"Te":                  true,
	"Trailer":             true,
	"Transfer-Encoding":   true,
	"Upgrade":             true,
}

// getScheme is the scheme the client used: https if the gateway ended TLS
// itself, otherwise what a trusted proxy says, otherwise http.
func getScheme(r *http.Request, trusted *httputil.Proxies) string {
	if r.TLS != nil {
		return "https"
	}
	if trusted != nil {
		if scheme := httputil.ForwardedProto(r, *trusted); scheme != "" {
			return scheme
		}
	}
	return "http"
}

// statusCodeClass returns the status code class.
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

// writeProxyError writes a proxy error response.
func writeProxyError(w http.ResponseWriter, message string, status int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(`{"error":"proxy_error","message":"` + message + `"}`))
}

// Close closes the proxy and releases resources.
func (p *ReverseProxy) Close() error {
	if transport, ok := p.transport.(*http.Transport); ok {
		transport.CloseIdleConnections()
	}
	return nil
}
