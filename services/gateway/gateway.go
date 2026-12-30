// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

// Package gateway provides the core API Gateway service.
package gateway

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"unheaded/pkg/httputil"
	"unheaded/pkg/logger"
	"unheaded/pkg/metrics"
	pqtls "unheaded/pkg/tls"
	wotanClient "unheaded/pkg/wotan-client"
	"unheaded/services/gateway/config"
	"unheaded/services/gateway/middleware"
	"unheaded/services/gateway/proxy"
	"unheaded/services/gateway/routes"
)

// CheckFunc is a function that performs a health check.
type CheckFunc func(ctx context.Context) error

// healthStatus represents the result of health checks.
type healthStatus struct {
	Healthy bool              `json:"healthy"`
	Checks  map[string]string `json:"checks"`
}

// healthManager manages simple health checks for the gateway.
type healthManager struct {
	checks map[string]CheckFunc
	mu     sync.RWMutex
}

// newHealthManager creates a new health manager.
func newHealthManager() *healthManager {
	return &healthManager{
		checks: make(map[string]CheckFunc),
	}
}

// Register adds a health check.
func (m *healthManager) Register(name string, check CheckFunc) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.checks[name] = check
}

// CheckAll runs all health checks and returns the aggregate status.
func (m *healthManager) CheckAll(ctx context.Context) *healthStatus {
	m.mu.RLock()
	defer m.mu.RUnlock()

	status := &healthStatus{
		Healthy: true,
		Checks:  make(map[string]string),
	}

	for name, check := range m.checks {
		if err := check(ctx); err != nil {
			status.Healthy = false
			status.Checks[name] = err.Error()
		} else {
			status.Checks[name] = "healthy"
		}
	}

	return status
}

// Gateway is the main API Gateway service.
type Gateway struct {
	cfg           *config.Config
	log           *logger.Logger
	metrics       *metrics.Registry
	router        *routes.Router
	healthChecker *proxy.HealthChecker
	rateLimiter   *middleware.RateLimiter
	wotan         *wotanClient.Client
	httpServer    *http.Server
	// http3Server (interface{} placeholder) was here for an HTTP/3 listener
	// but no code path ever assigned or read it. When HTTP/3 lands, declare
	// at the same time as Start/Stop wiring.
	healthMgr   *healthManager
	mu          sync.RWMutex
	running     bool
	alertCancel context.CancelFunc // for cancelling alert listener

	publish    func(ctx context.Context, topic string, payload []byte) error
	publishing chan struct{} // a place for each event under way
	dropping   atomic.Bool   // the last event found no place
}

// New creates a new Gateway instance.
func New(cfg *config.Config, log *logger.Logger) (*Gateway, error) {
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	proxies, err := cfg.RateLimit.Proxies()
	if err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}

	// Create metrics registry
	metricsReg := metrics.NewRegistry()

	// Create router
	router := routes.NewRouter(log, metricsReg)
	router.SetProxies(proxies)

	// Create health checker
	healthChecker := proxy.NewHealthChecker(30*time.Second, 5*time.Second, log)

	// Create rate limiter
	rateLimiter := middleware.NewRateLimiter(&cfg.RateLimit, log, metricsReg)

	// Create Wotan client
	var client *wotanClient.Client
	if cfg.Wotan.Enabled {
		var err error
		// gRPC for streams, HTTP polling only while gRPC is down (ADR-147).
		client, err = wotanClient.NewClientWithGRPC(cfg.Wotan.URL, cfg.Wotan.GRPCAddr)
		if err != nil {
			return nil, fmt.Errorf("failed to create wotan client: %w", err)
		}
	}

	// Create health manager
	healthMgr := newHealthManager()

	g := &Gateway{
		cfg:           cfg,
		log:           log,
		metrics:       metricsReg,
		router:        router,
		healthChecker: healthChecker,
		rateLimiter:   rateLimiter,
		wotan:         client,
		healthMgr:     healthMgr,
		publishing:    make(chan struct{}, maxPublishing),
	}
	if client != nil {
		g.publish = client.Publish
	}
	g.SetRoutes(cfg.Routes, &cfg.Circuit)

	return g, nil
}

// SetRoutes puts these routes in the place of the ones there are, and has the
// health checker ask after their backends: without that, a backend that
// failed once after a reload was never used again.
func (g *Gateway) SetRoutes(cfgs []config.RouteConfig, circuit *config.CircuitConfig) {
	g.router.ReplaceRoutes(cfgs, circuit)
	g.healthChecker.ForgetRoutes()
	for _, c := range cfgs {
		if route := g.router.GetRoute(c.Name); route != nil && c.HealthCheckURL != "" {
			g.healthChecker.RegisterRoute(c.Name, c.HealthCheckURL, route.LoadBalancer)
		}
	}
}

// buildHandler builds the HTTP handler with middleware chain.
func (g *Gateway) buildHandler() http.Handler {
	// Start with the router
	var handler http.Handler = g.router

	// Add middleware (applied in reverse order: the last is the first to see
	// a request)
	authMw := middleware.NewAuthMiddleware(&g.cfg.Auth, g.log)
	handler = authMw.Handler(handler)

	// Rate limiting, before the login: a refused login costs its address a
	// request, and no other address one.
	handler = g.rateLimiter.Handler(handler)

	// CORS, before both: a browser may read their refusals too
	corsMw := middleware.NewCORSMiddleware(&g.cfg.CORS)
	handler = corsMw.Handler(handler)

	// The request log and metrics, before all that refuse a request
	loggingMw := middleware.NewLoggingMiddleware(g.log, g.metrics)
	proxies, _ := g.cfg.RateLimit.Proxies() // New has judged it
	loggingMw.SetProxies(proxies)
	loggingMw.SetRouteLabel(g.routeLabel)
	handler = loggingMw.Handler(handler)

	// Wotan event publishing, inside tracing: an event names its trace.
	if g.wotan != nil {
		handler = g.wotanMiddleware(handler)
	}

	// Tracing (should be one of the first to execute)
	tracingMw := middleware.NewTracingMiddleware(g.cfg.Wotan.ServiceName)
	handler = tracingMw.Handler(handler)

	return handler
}

// routeLabel is the name of the route that serves r (the proxy's "route"
// label too), "unnamed" for a route without one, or "" for none: a metric
// label bounded by the configuration, not by the caller. A prefix would not
// do: a catch-all route's is "", and two routes may share one.
func (g *Gateway) routeLabel(r *http.Request) string {
	rt := g.router.Match(r.URL.Path)
	switch {
	case rt == nil:
		return ""
	case rt.Config.Name == "":
		return "unnamed"
	}
	return rt.Config.Name
}

// maxPublishing events are under way to Wotan at once, each for at most
// publishTimeout: a bus that hangs must not hold a goroutine for every
// request there is.
const (
	maxPublishing  = 64
	publishTimeout = 5 * time.Second
)

// wotanMiddleware publishes request events to Wotan.
func (g *Gateway) wotanMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The event is made here: the request is not to be read once its
		// handler has returned, and its context ends then.
		event := map[string]interface{}{
			"type":       "request",
			"method":     r.Method,
			"path":       r.URL.Path,
			"trace_id":   middleware.GetTraceID(r.Context()),
			"timestamp":  time.Now().UTC().Format(time.RFC3339Nano),
			"user_agent": r.UserAgent(),
			"remote_ip":  r.RemoteAddr,
		}
		select {
		case g.publishing <- struct{}{}:
			g.dropping.Store(false)
		default:
			if !g.dropping.Swap(true) {
				g.log.Warn().Int("under_way", maxPublishing).Msg("Wotan is slow: request events are dropped")
			}
			next.ServeHTTP(w, r)
			return
		}
		ctx := context.WithoutCancel(r.Context())
		go func() {
			defer func() { <-g.publishing }()
			ctx, cancel := context.WithTimeout(ctx, publishTimeout)
			defer cancel()
			payload, err := json.Marshal(event)
			if err != nil {
				g.log.Warn().Str("error", err.Error()).Msg("Failed to marshal request event")
				return
			}

			if err := g.publish(ctx, g.cfg.Wotan.Topic, payload); err != nil {
				g.log.Warn().Str("error", err.Error()).Msg("Failed to publish request event")
			}
		}()

		next.ServeHTTP(w, r)
	})
}

// Start starts the gateway.
func (g *Gateway) Start(ctx context.Context) error {
	// Before anything runs: TLS that was asked for and cannot be had ends the
	// gateway, it does not make a plaintext listener.
	var tlsCfg *tls.Config
	if l := g.cfg.ListenerTLS(); l.Enabled {
		var err error
		if tlsCfg, err = l.ServerTLSConfig(); err != nil {
			return fmt.Errorf("gateway listener: %w", err)
		}
	}

	g.mu.Lock()
	if g.running {
		g.mu.Unlock()
		return fmt.Errorf("gateway already running")
	}
	g.running = true
	g.mu.Unlock()

	// Join the gateway's own topic (published on by wotanMiddleware) and
	// stream alerts.critical (required by CLAUDE.md) in the background with
	// retry until Shutdown, so a Wotan that comes up after the gateway is
	// still joined. Start used to subscribe once and give up.
	if g.wotan != nil {
		wotanCtx, wotanCancel := context.WithCancel(context.Background())
		g.alertCancel = wotanCancel
		go func() {
			if err := g.wotan.SubscribeWithRetry(wotanCtx, g.cfg.Wotan.Topic, wotanName, nil); err == nil {
				g.log.Info().Str("topic", g.cfg.Wotan.Topic).Msg("joined gateway topic")
			}
		}()
		go g.listenForAlerts(wotanCtx)
	}

	// Build handler
	handler := g.buildHandler()

	// Create mux for system endpoints
	mux := http.NewServeMux()

	// Health endpoint
	mux.HandleFunc("/health", g.healthHandler)
	mux.HandleFunc("/health/live", g.livenessHandler)
	mux.HandleFunc("/health/ready", g.readinessHandler)
	mux.HandleFunc("/ready", g.readinessHandler) // Standard /ready endpoint (required by CLAUDE.md)

	// Metrics endpoint - always register /metrics (required by CLAUDE.md)
	mux.HandleFunc("/metrics", g.metricsHandler)
	if g.cfg.Metrics.Enabled && g.cfg.Metrics.Path != "" && g.cfg.Metrics.Path != "/metrics" {
		mux.HandleFunc(g.cfg.Metrics.Path, g.metricsHandler)
	}

	// Routes info endpoint
	mux.Handle("/_routes", routes.NewRoutesHandler(g.router))

	// All other requests go to the gateway
	mux.Handle("/", handler)

	proxies, _ := g.cfg.RateLimit.Proxies() // New has judged it

	// Create HTTP server
	g.httpServer = &http.Server{
		ReadHeaderTimeout: 10 * time.Second,
		Addr:              fmt.Sprintf(":%d", g.cfg.Server.HTTPPort),
		Handler:           httputil.CountUnknownProxies("gateway", proxies, mux),
		ReadTimeout:       g.cfg.Server.ReadTimeout,
		WriteTimeout:      g.cfg.Server.WriteTimeout,
		IdleTimeout:       g.cfg.Server.IdleTimeout,
		MaxHeaderBytes:    g.cfg.Server.MaxHeaderBytes,
		TLSConfig:         tlsCfg,
	}

	// Start health checker
	g.healthChecker.Start()

	// Register health checks
	g.healthMgr.Register("gateway", func(ctx context.Context) error {
		return nil // Gateway is healthy if running
	})

	g.log.Info().
		Int("http_port", g.cfg.Server.HTTPPort).
		Int("routes", len(g.cfg.Routes)).
		Bool("tls", tlsCfg != nil).
		Msg("Starting API Gateway")

	// Start HTTP server
	errCh := make(chan error, 1)
	go func() {
		// pkg/tls's listener (ADR-159): net/http's own would take classical
		// clients.
		if err := pqtls.ListenAndServe(g.httpServer); err != nil && err != http.ErrServerClosed {
			errCh <- err
		}
	}()

	// Wait for context cancellation or error
	select {
	case <-ctx.Done():
		return g.Shutdown()
	case err := <-errCh:
		return err
	}
}

// Shutdown gracefully shuts down the gateway.
func (g *Gateway) Shutdown() error {
	g.mu.Lock()
	if !g.running {
		g.mu.Unlock()
		return nil
	}
	g.running = false
	g.mu.Unlock()

	g.log.Info().Msg("Shutting down API Gateway")

	// Cancel alert listener
	if g.alertCancel != nil {
		g.alertCancel()
	}

	// Create shutdown context with timeout
	ctx, cancel := context.WithTimeout(context.Background(), g.cfg.Server.ShutdownTimeout)
	defer cancel()

	// Stop health checker
	g.healthChecker.Stop()

	// Stop rate limiter
	g.rateLimiter.Stop()

	// Close router
	_ = g.router.Close()

	// Close Wotan client
	if g.wotan != nil {
		_ = g.wotan.Close()
	}

	// Shutdown HTTP server
	if err := g.httpServer.Shutdown(ctx); err != nil {
		g.log.Error().Str("error", err.Error()).Msg("HTTP server shutdown error")
		return err
	}

	g.log.Info().Msg("API Gateway shutdown complete")
	return nil
}

// wotanName is the name the gateway joins Wotan topics as.
const wotanName = "gateway-service"

// listenForAlerts streams alerts.critical to handleCriticalAlert until ctx
// ends, rejoining and reopening the stream whenever Wotan is away.
func (g *Gateway) listenForAlerts(ctx context.Context) {
	if g.wotan == nil {
		return
	}
	_ = g.wotan.SubscribeWithRetry(ctx, "alerts.critical", wotanName, func(msg *wotanClient.Message) {
		g.handleCriticalAlert(ctx, msg)
	})
}

// handleCriticalAlert processes critical alerts
func (g *Gateway) handleCriticalAlert(ctx context.Context, msg *wotanClient.Message) {
	if msg == nil {
		return
	}

	g.log.Warn().
		Str("message_id", msg.MessageID).
		Str("topic", msg.Topic).
		Msg("received critical alert - gateway monitoring")

	// Gateway can respond to alerts by potentially updating route health status
	// or triggering circuit breakers
	_ = ctx
}

// healthHandler handles health check requests.
func (g *Gateway) healthHandler(w http.ResponseWriter, r *http.Request) {
	status := g.healthMgr.CheckAll(r.Context())

	code := http.StatusOK
	if !status.Healthy {
		code = http.StatusServiceUnavailable
	}

	httputil.WriteJSON(w, code, status)
}

// livenessHandler handles Kubernetes liveness probe.
func (g *Gateway) livenessHandler(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"status":"alive"}`))
}

// readinessHandler handles Kubernetes readiness probe.
func (g *Gateway) readinessHandler(w http.ResponseWriter, r *http.Request) {
	// Check if we have at least one healthy backend
	routeInfos := g.router.Info()
	hasHealthyBackend := false

	for _, info := range routeInfos {
		if len(info.HealthyBackends) > 0 {
			hasHealthyBackend = true
			break
		}
	}

	if !hasHealthyBackend && len(routeInfos) > 0 {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"status":"not_ready","reason":"no_healthy_backends"}`))
		return
	}

	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"status":"ready"}`))
}

// metricsHandler handles Prometheus metrics endpoint.
func (g *Gateway) metricsHandler(w http.ResponseWriter, r *http.Request) {
	// The default registry rides along: go_*, process_* and what linked
	// libraries register at load (pkg/wotan-client) never reached this
	// scrape before ADR-094 step 5. GatherAll also skips a nil registry.
	metrics.HandlerFor(g.metrics, metrics.DefaultRegistry).ServeHTTP(w, r)
}

// GetRouter returns the gateway router.
func (g *Gateway) GetRouter() *routes.Router {
	return g.router
}

// GetMetrics returns the metrics registry.
func (g *Gateway) GetMetrics() *metrics.Registry {
	return g.metrics
}

// IsRunning returns whether the gateway is running.
func (g *Gateway) IsRunning() bool {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.running
}
