// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

// Package server provides the main dashboard backend HTTP server.
// It aggregates metrics, health, and events from all Kingdom services
// and provides REST API endpoints and WebSocket streaming.
//
// Enhanced endpoints:
//   - WS /api/v1/stream - Real-time metrics stream with filtering support
//   - GET /api/v1/traces - Trace data (when trace collector is available)
//   - GET /api/v1/aggregated - Aggregated data from all sources
package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net"
	"net/http"
	"os"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	wotanClient "unheaded/pkg/wotan-client"

	"database/sql"

	ebpfPkg "unheaded/cmd/dashboard-backend/internal/ebpf"
	"unheaded/cmd/dashboard-backend/internal/events"
	"unheaded/cmd/dashboard-backend/internal/health"
	"unheaded/cmd/dashboard-backend/internal/logs"
	"unheaded/cmd/dashboard-backend/internal/logsource"
	"unheaded/cmd/dashboard-backend/internal/names"
	"unheaded/cmd/dashboard-backend/internal/tyrin"
	"unheaded/cmd/dashboard-backend/internal/websocket"
	"unheaded/pkg/auth"
	"unheaded/pkg/bff"
	"unheaded/pkg/compliance/well"
	"unheaded/pkg/cryptopolicy"
	"unheaded/pkg/database"
	"unheaded/pkg/discovery"
	"unheaded/pkg/httputil"
	"unheaded/pkg/logger"
	"unheaded/pkg/metrics"
	"unheaded/pkg/ports"
	utls "unheaded/pkg/tls"
	"unheaded/pkg/vmquery"
)

var (
	// ErrNilConfig indicates nil configuration
	ErrNilConfig = errors.New("config cannot be nil")
)

// Config holds dashboard backend server configuration
type Config struct {
	// Server
	ListenAddr   string
	ReadTimeout  time.Duration
	WriteTimeout time.Duration

	// Wotan
	WotanAddr string
	// WotanClient is the process's one Wotan client (ADR-147 Phase 7):
	// the health persister streams on it; nil turns persistence off.
	WotanClient *wotanClient.Client
	// WotanAbsent says this host runs no Wotan on purpose
	// (DASHBOARD_WOTAN=absent, wotan_absent.go): no address, no client,
	// nothing subscribes, and /ready does not fail for it.
	WotanAbsent bool

	// Hosts are the hosts this dashboard knows (DASHBOARD_HOSTS).
	Hosts []names.Host

	// Names says what a flow's endpoints are called (ADR-161); nil: nothing
	// does.
	Names interface {
		Names(ctx context.Context, addrs []string) map[string]names.Name
	}
	ServiceName string

	// Components
	WebSocketConfig *websocket.Config
	HealthConfig    *health.Config
	EventsConfig    *events.Config
	// Service endpoint overrides (name → "host:port")
	ServiceEndpoints map[string]string

	// eBPF ingestor (optional — set when trace-collector is publishing)
	EBPFIngestor *ebpfPkg.Ingestor

	// StaticFS provides embedded static files for the dashboard UI.
	// When nil, falls back to filesystem-relative "static" directory.
	StaticFS fs.FS

	// LogSource is the log store the viewer reads (ADR-164); nil: the
	// viewer says that none is configured. LogSettings are its live view's;
	// the zero value is the defaults.
	LogSource   logsource.Source
	LogSettings logs.Settings

	// VMUrl is the VictoriaMetrics base URL every metric is read from
	// (ADR-147 decision 9; e.g. "http://victoria:8428"). Empty: the metric
	// endpoints answer 503.
	VMUrl string

	// ComplianceRoot holds compliance/catalog/ (ADR-097); empty disables the
	// /api/v1/compliance/* endpoints (they answer 503).
	ComplianceRoot string
	// ComplianceEvidence is the evidence file written by
	// cmd/compliance-evidence. Missing = every control NOT_ASSESSED.
	ComplianceEvidence string
	// MapRecord is the file cmd/chronicle writes; empty: /api/v1/map answers 503.
	MapRecord string

	// DevPlaintext (-dev-plaintext, or AUTH_BFF_DEV_PLAINTEXT=true) is for
	// the compose stack before internal TLS: the login session cookie
	// drops Secure and the issuer may be plain http (pkg/bff).
	DevPlaintext bool

	// ReadyTimeout bounds one /ready check of a dependency (default 1s) and
	// ReadyCache how long its answer is kept (default 5s).
	ReadyTimeout time.Duration
	ReadyCache   time.Duration

	// LLMEnergyCache is how long /api/v1/llm/energy keeps an answer before
	// the Well's view is read again (-llm-energy-cache, default 1m).
	LLMEnergyCache time.Duration
}

// DefaultConfig returns default server configuration
func DefaultConfig() *Config {
	return &Config{
		ListenAddr:   ports.DefaultAddr(ports.DashboardBackend),
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 15 * time.Second,
		WotanAddr:    "localhost:18000", // Wotan HTTP (18001 is gRPC)
		ServiceName:  "dashboard-backend",
	}
}

// Validate validates configuration
func (c *Config) Validate() error {
	if c == nil {
		return ErrNilConfig
	}
	if c.ListenAddr == "" {
		c.ListenAddr = ports.DefaultAddr(ports.DashboardBackend)
	}
	if c.ReadTimeout == 0 {
		c.ReadTimeout = 15 * time.Second
	}
	if c.WriteTimeout == 0 {
		c.WriteTimeout = 15 * time.Second
	}
	switch {
	case c.WotanAbsent && (c.WotanAddr != "" || c.WotanClient != nil):
		return errors.New("wotan is set absent and has an address or a client: one or the other")
	case !c.WotanAbsent && c.WotanAddr == "":
		return errors.New("wotan address required (a host without Wotan says so: " + EnvWotan + "=" + WotanAbsentValue + ")")
	}
	if c.ServiceName == "" {
		c.ServiceName = "dashboard-backend"
	}

	// Use defaults for sub-configs if not provided
	if c.WebSocketConfig == nil {
		c.WebSocketConfig = websocket.DefaultConfig()
	}
	if c.HealthConfig == nil {
		c.HealthConfig = health.DefaultConfig()
	}
	if c.EventsConfig == nil {
		c.EventsConfig = events.DefaultConfig()
		c.EventsConfig.WotanAddr = c.WotanAddr
		c.EventsConfig.Client = c.WotanClient
		c.EventsConfig.Absent = c.WotanAbsent
		c.EventsConfig.ServiceName = c.ServiceName
	}
	if c.EventsConfig.Absent != c.WotanAbsent {
		return errors.New("the event streamer and the server disagree on whether this host has Wotan")
	}
	return nil
}

// TraceCollector interface for trace collection (pkg/tracing compatible)
type TraceCollector interface {
	QueryTraces(ctx context.Context, query *TraceQuery) (*TraceQueryResult, error)
	GetTrace(ctx context.Context, traceID string) (interface{}, error)
}

// TraceQuery represents query parameters for traces
type TraceQuery struct {
	ServiceName string
	StartTime   *time.Time
	EndTime     *time.Time
	MinDuration time.Duration
	MaxDuration time.Duration
	HasError    *bool
	SpanName    string
	Limit       int
	Offset      int
}

// TraceQueryResult represents query results
type TraceQueryResult struct {
	Traces  []interface{} `json:"traces"`
	Total   int           `json:"total"`
	HasMore bool          `json:"has_more"`
}

// HealthAggregator interface for health aggregation
type HealthAggregator interface {
	GetSystemHealth() *SystemHealthStatus
	GetChecks() []interface{}
	RegisterCheck(check interface{}) error
	Close() error
}

// SystemHealthStatus represents aggregated health status
type SystemHealthStatus struct {
	Status         string                 `json:"status"`
	TotalCount     int                    `json:"total_count"`
	HealthyCount   int                    `json:"healthy_count"`
	DegradedCount  int                    `json:"degraded_count"`
	UnhealthyCount int                    `json:"unhealthy_count"`
	Checks         map[string]interface{} `json:"checks,omitempty"`
}

// KingdomHost represents a known host in the Kingdom infrastructure.
type KingdomHost struct {
	ID         string `json:"id"`
	Addr       string `json:"addr"`
	Type       string `json:"type"`        // "bare-metal", "docker", "lxd", "nixos"
	MetricsURL string `json:"metrics_url"` // e.g. "http://192.168.13.1:16671/metrics"
}

// kingdomHosts are the hosts page's: each known host as its huginn describes
// it, or this machine alone when none is named.
func kingdomHosts(hosts []names.Host) []KingdomHost {
	if len(hosts) == 0 {
		return []KingdomHost{{ID: "local", Type: "bare-metal"}}
	}
	out := make([]KingdomHost, 0, len(hosts))
	for _, h := range hosts {
		addr := h.Addrs[0].String()
		out = append(out, KingdomHost{ID: h.Name, Addr: addr, Type: "bare-metal", MetricsURL: "http://" + net.JoinHostPort(addr, "9110") + "/host-summary"})
	}
	return out
}

// Server is the main dashboard backend server
type Server struct {
	config *Config
	log    *logger.Logger

	// HTTP server
	httpServer *http.Server
	mux        *http.ServeMux

	// Components
	wsServer      *websocket.Server
	healthMonitor *health.Monitor
	eventStreamer *events.Streamer
	// vm reads every metric from VictoriaMetrics (nil: no --vm-url).
	vm               *vmquery.Client
	traceCollector   TraceCollector    // Optional: set via SetTraceCollector
	healthAggregator HealthAggregator  // Optional: set via SetHealthAggregator
	ebpfIngestor     *ebpfPkg.Ingestor // Optional: set via config when trace-collector active
	// viewerPacketsDropped counts packet and flow events left out of the live view
	// because they are this dashboard's own WebSocket traffic (isViewerFlow).
	viewerPacketsDropped atomic.Int64

	// PostgreSQL health persistence (optional — nil when Postgres unavailable)
	// well is nil until The Well is connected. wellRetry: it is configured
	// but did not answer at start, so Start keeps trying (wellConnect).
	well        atomic.Pointer[wellConn]
	wellRetry   bool
	wellConnect func(context.Context) (*sql.DB, error)

	// readyState caches /ready's answer (ready.go)
	readyState readiness
	// topology caches /api/v1/topology's answer (topology.go)
	topology topologyState
	// cryptoPolicy is the policy the crypto tile judges by: this process's
	// (crypto_summary.go; a test puts another in its place).
	cryptoPolicy func() *cryptopolicy.Policy

	// Trace pipeline buffer (last 1000 events from traces.* topics)
	traceBuffer *TraceBuffer

	// Log aggregation
	logs *logs.Viewer // the log store (ADR-164)

	// Stream subscriptions for /api/v1/stream
	streamSubs   map[chan *StreamMessage]StreamFilter
	streamSubsMu sync.RWMutex

	// Metrics
	metricsRegistry *metrics.Registry
	httpRequests    *metrics.CounterVec
	httpDuration    *metrics.HistogramVec
	wsConnections   *metrics.Gauge
	streamClients   *metrics.Gauge
	// healthTargets is unheaded_dashboard_health_targets{module}: registered
	// health targets per module, "" for the platform's (ADR-149).
	healthTargets *metrics.GaugeVec

	// complianceMetrics is nil unless ComplianceRoot is set (ADR-098).
	complianceMetrics *complianceMetrics
	// compliance is the crosswalk source (nil without ComplianceRoot).
	compliance *complianceSource
	// energy serves ADR-120's figure from the Well's reporting view.
	energy *llmEnergy
	// bff is the browser login (nil unless auth is on with AUTH_ISSUER_URL).
	bff *bff.BFF

	// Service config management
	configLoader *discovery.ServiceConfigLoader

	// Kingdom host registry for /api/v1/hosts
	hosts     []KingdomHost
	startedAt time.Time

	// Static file system for embedded dashboard UI
	staticFS http.FileSystem
	executor *executorProxy // nil: ZHEN_AGENTD_URL unset, the revert answers 503
	verdicts verdictsSource // nil: TYRIN_URL unset, /verdicts says so

	// Lifecycle
	started      bool
	shutdown     chan struct{}
	shutdownOnce sync.Once
	wg           sync.WaitGroup
}

// StreamMessage represents a message sent through the /api/v1/stream WebSocket
type StreamMessage struct {
	Type      string      `json:"type"` // metrics, health, trace, event, flow
	Service   string      `json:"service,omitempty"`
	Timestamp time.Time   `json:"timestamp"`
	Data      interface{} `json:"data"`
}

// TraceEvent represents a unified trace event from the eBPF pipeline.
// These are produced by the trace-collector and published to Wotan traces.* topics.
type TraceEvent struct {
	TraceID   string  `json:"trace_id"`
	Timestamp int64   `json:"timestamp"` // Unix milliseconds
	Src       string  `json:"src"`
	Dst       string  `json:"dst"`
	Protocol  string  `json:"protocol"`
	RTTMs     float64 `json:"rtt_ms"`
	FlowState string  `json:"flow_state"`
	HopCount  int     `json:"hop_count"`
	PacketLen int     `json:"packet_len"`
	EventType string  `json:"event_type"` // "packet", "flow", "latency", "correlated"
}

// TraceBuffer is a bounded ring buffer storing recent TraceEvents.
type TraceBuffer struct {
	events []TraceEvent
	size   int
	mu     sync.RWMutex
}

// dashboardCSP is the dashboard's Content-Security-Policy (S-IRON-GATE Step
// 298): scripts only from this origin (no inline handlers), inline styles
// still allowed until the SPA's style attributes move to classes, and the
// live views' WebSocket / EventSource on this origin. Forms submit only to
// this origin, whatever markup reaches a page.
const dashboardCSP = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self' ws: wss:; frame-ancestors 'none'; base-uri 'none'; form-action 'self'"

// withSecurityHeaders sets clickjacking / MIME-sniff / referrer protections on
// every response.
func withSecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Frame-Options", "DENY")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-XSS-Protection", "1; mode=block")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		next.ServeHTTP(w, r)
	})
}

// NewTraceBuffer creates a new trace buffer with the given capacity.
func NewTraceBuffer(size int) *TraceBuffer {
	return &TraceBuffer{
		events: make([]TraceEvent, 0, size),
		size:   size,
	}
}

// Add appends a trace event, evicting the oldest if at capacity.
func (tb *TraceBuffer) Add(e TraceEvent) {
	tb.mu.Lock()
	defer tb.mu.Unlock()
	tb.events = append(tb.events, e)
	if len(tb.events) > tb.size {
		tb.events = tb.events[len(tb.events)-tb.size:]
	}
}

// Recent returns up to n most recent events, newest first.
func (tb *TraceBuffer) Recent(n int) []TraceEvent {
	tb.mu.RLock()
	defer tb.mu.RUnlock()
	if n > len(tb.events) {
		n = len(tb.events)
	}
	if n == 0 {
		return []TraceEvent{}
	}
	out := make([]TraceEvent, n)
	for i := 0; i < n; i++ {
		out[i] = tb.events[len(tb.events)-1-i]
	}
	return out
}

// Count returns the number of buffered events.
func (tb *TraceBuffer) Count() int {
	tb.mu.RLock()
	defer tb.mu.RUnlock()
	return len(tb.events)
}

// StreamFilter defines filtering options for the stream
type StreamFilter struct {
	Types    []string // Filter by message types (metrics, health, trace, event, flow)
	Services []string // Filter by service names
	MinLevel string   // Minimum severity level for events (info, warning, error, critical)
}

// NewServer creates a new dashboard backend server
func NewServer(config *Config, log *logger.Logger) (*Server, error) {
	if err := config.Validate(); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}

	if log == nil {
		log = logger.New(nil)
	}

	// Create WebSocket server
	wsServer, err := websocket.NewServer(config.WebSocketConfig, log)
	if err != nil {
		return nil, fmt.Errorf("create websocket server: %w", err)
	}
	wsServer.SetProxies(auth.LoadServiceAuthConfig("dashboard-backend").Proxies)

	// Every metric is read from VictoriaMetrics (ADR-147 decision 9).
	vm, err := newVMClient(config.VMUrl)
	if err != nil {
		return nil, fmt.Errorf("victoriametrics: %w", err)
	}

	// Create health monitor
	healthMonitor, err := health.NewMonitor(config.HealthConfig, log)
	if err != nil {
		return nil, fmt.Errorf("create health monitor: %w", err)
	}

	// Create event streamer
	eventStreamer, err := events.NewStreamer(config.EventsConfig, log)
	if err != nil {
		return nil, fmt.Errorf("create event streamer: %w", err)
	}

	// Create log aggregation components
	logSettings := config.LogSettings
	if logSettings == (logs.Settings{}) {
		logSettings = logs.DefaultSettings()
	}

	// The topology's window, bound and cache (ADR-076); a value that cannot
	// be used stops the start.
	topoSet, err := topologySettingsFromEnv()
	if err != nil {
		return nil, fmt.Errorf("topology: %w", err)
	}

	// Initialize service config loader
	cfgLoader := discovery.NewServiceConfigLoader()

	s := &Server{
		config:        config,
		log:           log,
		wsServer:      wsServer,
		vm:            vm,
		healthMonitor: healthMonitor,
		eventStreamer: eventStreamer,
		ebpfIngestor:  config.EBPFIngestor,
		traceBuffer:   NewTraceBuffer(1000),
		logs:          logs.New(config.LogSource, logSettings),
		streamSubs:    make(map[chan *StreamMessage]StreamFilter),
		configLoader:  cfgLoader,
		hosts:         kingdomHosts(config.Hosts),
		startedAt:     time.Now(),
		shutdown:      make(chan struct{}),
	}
	s.topology.set = topoSet
	// The crypto policy of this process, read once (a file that does not
	// load stops the start, as for every reader of it).
	policy := cryptopolicy.Process()
	s.cryptoPolicy = func() *cryptopolicy.Policy { return policy }

	// Optional: connect to PostgreSQL (The Well) for health persistence.
	// Without credentials the dashboard works identically, in memory only.
	// With them, a Well that does not answer yet is waited for (Start):
	// after a hard stop Postgres recovers for a minute or two while the
	// stack starts, and one failed ping at start used to leave persistence
	// off and /ready at 503 until someone restarted the container
	// (2026-12-22, eight and a half hours).
	s.wellConnect = connectWell
	wellDB, wellErr := s.wellConnect(context.Background())
	switch {
	case wellErr == nil:
		s.setWell(wellDB)
		log.Info().Msg("Postgres connected — health persistence enabled (The Well)")
	case errors.Is(wellErr, database.ErrMissingCredentials):
		log.Warn().Err(wellErr).Msg("Postgres unavailable — health persistence disabled")
	default:
		s.wellRetry = true
		log.Warn().Err(wellErr).Msg("Postgres unavailable — health persistence waits for it, retrying in the background")
	}

	// The log buffer starts empty. It used to be seeded with startup lines
	// nobody logged and a "health check OK" per service every 15 s that
	// checked nothing; a Logs page showing those is worse than an empty one.

	// Initialize metrics
	s.initMetrics()

	// The third-party register (ADR-163); without TYRIN_URL the page says so.
	switch reg, err := tyrin.FromEnv(auth.LoadServiceAuthConfig("dashboard-backend")); {
	case err == nil:
		s.verdicts = reg
	case !errors.Is(err, tyrin.ErrNotConfigured):
		return nil, fmt.Errorf("verdicts: %w", err)
	}

	// The executor's API revert (ADR-157; executor_proxy.go).
	xp, err := executorProxyFromEnv(auth.LoadServiceAuthConfig("dashboard-backend"))
	if err != nil {
		return nil, err
	}
	s.executor = xp

	// Setup HTTP routes
	s.mux = http.NewServeMux()
	s.setupRoutes()

	// Auth (AUTH_ENABLED=true, ADR-103): browser login + session cookie,
	// service tokens, API keys; see auth_bff.go. A configuration auth
	// cannot use refuses to start rather than serve open.
	httpHandler, err := s.wrapAuth(auth.LoadServiceAuthConfig("dashboard-backend"), capturePattern(s.mux))
	if err != nil {
		return nil, err
	}
	// Security headers on every response; the CSP is set further out.
	httpHandler = withSecurityHeaders(httpHandler)
	// Outermost, so auth rejections are counted, and have a line, too.
	httpHandler = s.instrumentHTTP(httpHandler)
	httpHandler = httputil.AccessLogFunc(httpHandler, httputil.LogAccess(log), httputil.AccessConfig{
		Proxies: auth.LoadServiceAuthConfig("dashboard-backend").Proxies,
		Quiet:   staticPaths,
	})
	// The cross-service family CLAUDE.md requires, on the default registry.
	httpHandler = httputil.SecurityHeaders(httputil.NewServiceMetrics("dashboard").Instrument(s.mux, httpHandler), httputil.WithCSP(dashboardCSP))

	s.httpServer = &http.Server{
		ReadHeaderTimeout: 10 * time.Second,
		Addr:              config.ListenAddr,
		Handler:           httpHandler,
		ReadTimeout:       config.ReadTimeout,
		WriteTimeout:      config.WriteTimeout,
		IdleTimeout:       5 * config.ReadTimeout,
		MaxHeaderBytes:    1 << 20, // 1 MB
	}
	// TLS from UNHEADED_TLS_* (S-IRON-GATE Phase 8): misconfigured TLS is an
	// error, never a plaintext listener.
	if _, err := utls.ConfigureFront(s.httpServer); err != nil {
		return nil, err
	}

	return s, nil
}

// RegisterCollectors adds collectors owned by other packages to the registry
// this server serves at /metrics. Shared packages (e.g. pkg/logagg) must not
// register globally: only wotan serves the Prometheus client registry, so a
// package-level metric would be invisible here.
func (s *Server) RegisterCollectors(collectors ...metrics.Collector) error {
	for _, c := range collectors {
		if err := s.metricsRegistry.Register(c); err != nil {
			return fmt.Errorf("register collector: %w", err)
		}
	}
	return nil
}

// initMetrics initializes Prometheus metrics
func (s *Server) initMetrics() {
	s.metricsRegistry = metrics.NewRegistry()

	s.httpRequests = metrics.NewCounterVec(
		"dashboard_http_requests_total",
		"Total HTTP requests",
		nil,
		[]string{"method", "path", "status"},
	)
	s.metricsRegistry.MustRegister(s.httpRequests)

	s.httpDuration = metrics.NewHistogramVec(
		metrics.HistogramOpts{
			Name:    "dashboard_http_request_duration_seconds",
			Help:    "HTTP request duration in seconds",
			Buckets: metrics.DefaultBuckets,
		},
		[]string{"method", "path"},
	)
	s.metricsRegistry.MustRegister(s.httpDuration)

	s.wsConnections = metrics.NewGauge(
		"dashboard_websocket_connections",
		"Current WebSocket connections",
		nil,
	)
	s.metricsRegistry.MustRegister(s.wsConnections)

	s.streamClients = metrics.NewGauge(
		"dashboard_stream_clients",
		"Current /api/v1/stream clients",
		nil,
	)
	s.metricsRegistry.MustRegister(s.streamClients)

	s.healthTargets = metrics.NewGaugeVec("unheaded_dashboard_health_targets",
		"Registered health targets per module; module=\"\" is the platform's (ADR-149)", nil, []string{"module"})
	s.metricsRegistry.MustRegister(s.healthTargets)
}

// setupRoutes configures HTTP routes
func (s *Server) setupRoutes() {
	// WebSocket endpoints
	s.mux.HandleFunc("/ws", s.wsServer.HandleWebSocket)
	s.mux.HandleFunc("/ws/metrics", s.wsServer.HandleWebSocket)

	// Health checks
	s.mux.HandleFunc("/health", httputil.ProbeMethods(s.handleHealth))
	s.mux.HandleFunc("/ready", httputil.ProbeMethods(s.handleReady))

	// Metrics endpoint (Prometheus format)
	// The default registry carries go_*, process_* and what linked libraries
	// register at load: pkg/wotan-client's dead-letter, retry, ordering and
	// timeout counters, pkg/ebpf's program gauges. Before ADR-094 step 5 this
	// service served only its own registry, so none of those reached a scrape.
	s.mux.Handle("/metrics", metrics.HandlerFor(s.metricsRegistry, metrics.DefaultRegistry))

	// API v1 endpoints
	s.mux.HandleFunc("/api/v1/metrics", s.handleAPIMetrics)
	s.mux.HandleFunc("/api/v1/metrics/query", s.handleMetricsQuery)
	s.mux.HandleFunc("/api/v1/metrics/summary", s.handleMetricsSummary)
	s.mux.HandleFunc("/api/v1/services", s.handleServices)
	s.mux.HandleFunc("/api/v1/services/", s.handleServiceByName)
	s.mux.HandleFunc("/api/v1/events", s.handleEvents)
	s.mux.HandleFunc("/api/v1/events/summary", s.handleEventsSummary)
	s.mux.HandleFunc("/api/v1/health", s.handleSystemHealth)
	s.mux.HandleFunc("/api/v1/health/history", s.handleHealthHistory)
	s.mux.HandleFunc("/api/v1/health/", s.handleServiceHealth)
	s.mux.HandleFunc("/api/v1/flows", s.handleFlows)
	s.mux.HandleFunc("/api/v1/stats", s.handleStats)

	// New enhanced endpoints
	s.mux.HandleFunc("/api/v1/stream", s.handleStreamWebSocket)
	s.mux.HandleFunc("/api/v1/traces", s.handleTraces)
	s.mux.HandleFunc("/api/v1/traces/", s.handleTraceByID)
	s.mux.HandleFunc("/api/v1/aggregated", s.handleAggregated)
	s.mux.HandleFunc("/api/v1/aggregated/metrics", s.handleAggregatedMetrics)
	s.mux.HandleFunc("/api/v1/aggregated/health", s.handleAggregatedHealth)

	// The log viewer
	s.mux.HandleFunc(logsPath, s.logs.History)
	s.mux.HandleFunc(logsPath+"/services", s.logs.Services)
	s.mux.HandleFunc(logsStreamPath, s.logs.Stream)

	// eBPF endpoints (Campaign 2.2)
	s.mux.HandleFunc("/api/v1/latency", s.handleLatency)
	s.mux.HandleFunc("/api/v1/ebpf/stats", s.handleEBPFStats)
	s.mux.HandleFunc("/api/v1/ebpf/events", s.handleEBPFEvents)

	// Host metrics endpoint
	s.mux.HandleFunc("/api/v1/hosts", s.handleHosts)

	// Hosts, services and which is on which (ADR-076, re-scoped)
	s.mux.HandleFunc(topologyPath, s.handleTopology)

	// The crypto tile's numbers (ADR-160, "Views")
	s.mux.HandleFunc(cryptoSummaryPath, s.handleCryptoSummary)

	// The Well as ops_reader, one connection for both readers below. No
	// password set means no connection attempt (FND-007).
	opsWell := well.NewLazy(well.OpsConfigFromEnv(), 30*time.Second)
	opsWell.Env = "WELL_OPS_PASSWORD (WELL_OPS_USER defaults to ops_reader)"

	// Estimated energy of today's LLM requests (ADR-120).
	s.energy = newLLMEnergy(opsWell, s.config.LLMEnergyCache, s.log)
	s.mux.HandleFunc(llmEnergyPath, s.energy.handle)

	// Compliance crosswalk (ADR-097).
	var cs *complianceSource
	if s.config.ComplianceRoot != "" {
		// The dashboard only reads compliance data: files only without the Well.
		cs = &complianceSource{root: s.config.ComplianceRoot, evidencePath: s.config.ComplianceEvidence,
			ops:    opsWell,
			config: well.NewLazy(well.ConfigFromEnv(), 30*time.Second)}
		cs.config.Env = "WELL_CONFIG_PASSWORD (WELL_CONFIG_USER defaults to config_reader)"
		// The profile switch writes as config_admin; without its password
		// switching answers 503 and nothing else changes.
		cs.admin = well.NewLazy(complianceAdminConfig(), 30*time.Second)
		cs.admin.Env = "WELL_CONFIG_ADMIN_PASSWORD (WELL_CONFIG_ADMIN_USER defaults to config_admin)"
	}
	s.mux.HandleFunc("GET "+executorPrefix+"{id}/revert-challenge", s.executor.handle)
	s.mux.HandleFunc("POST "+executorPrefix+"{id}/revert", s.executor.handle)

	s.mux.HandleFunc("/api/v1/compliance/summary", cs.handleSummary)
	s.mux.HandleFunc("/api/v1/compliance/frameworks/{id}", cs.handleFramework)
	s.mux.HandleFunc("/api/v1/compliance/findings", cs.handleFindings)
	s.mux.HandleFunc("/api/v1/compliance/profiles", cs.handleProfiles)
	s.mux.HandleFunc(complianceProfileSwitchPath, cs.handleProfileSwitch)
	s.compliance = cs
	if cs != nil {
		s.complianceMetrics = newComplianceMetrics(cs)
		for _, c := range s.complianceMetrics.collectors() {
			s.metricsRegistry.MustRegister(c)
		}
	}

	// The record behind the map page (cmd/chronicle).
	s.mux.HandleFunc(mapPath, s.handleMap)

	// Third-party register, read from Tyrin (ADR-113, ADR-163).
	s.mux.HandleFunc("/api/v1/verdicts", s.handleVerdicts)

	// Service config management endpoints (S47)
	s.mux.HandleFunc("/api/v1/services/config/", s.handleServiceConfig)
	s.mux.HandleFunc("/api/v1/infrastructure", s.handleInfrastructure)
	s.mux.HandleFunc("/api/v1/infrastructure/containers", s.handleInfraContainers)

	// RFC 9116 vulnerability-report contact (public; skipped by auth).
	s.mux.HandleFunc(securityTxtPath, handleSecurityTxt)

	// The login panel script (pkg/bff), served with auth on or off: with
	// auth off it finds no /auth/me and shows nothing.
	s.mux.HandleFunc("/auth/auth.js", bff.ServeAuthJS)
	s.mux.HandleFunc("/auth/nav.js", bff.ServeNavJS) // the Kingdom menu, with auth on or off

	// Static file serving for dashboard UI
	var staticFS http.FileSystem
	if s.config.StaticFS != nil {
		staticFS = http.FS(s.config.StaticFS)
	} else {
		staticFS = http.Dir("static")
	}
	s.staticFS = staticFS
	staticHandler := httputil.Files(staticFS)
	s.mux.Handle("/static/", http.StripPrefix("/static/", staticHandler))

	// Serve dashboard pages
	s.mux.HandleFunc("/logs", s.handleStaticFile("logs.html"))
	s.mux.HandleFunc("/compliance", s.handleStaticFile("compliance.html"))
	s.mux.HandleFunc("/verdicts", s.handleStaticFile("verdicts.html"))
	s.mux.HandleFunc("/map", s.handleStaticFile("map.html"))
	s.mux.HandleFunc("/", s.handleStaticIndex)
}

// staticPaths are the pages' own files, at debug in the access log.
var staticPaths = []string{"/css/", "/js/", "/dashboard.js", "/styles.css"}

// handleStaticIndex serves the dashboard index.html
func (s *Server) handleStaticIndex(w http.ResponseWriter, r *http.Request) {
	// Only serve index.html for exact root path or explicit request
	if r.URL.Path != "/" && r.URL.Path != "/index.html" {
		// Serve from embedded/filesystem static files
		f, err := s.staticFS.Open(r.URL.Path)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		f.Close() // #nosec G104 -- close on a read/cleanup path; nothing was buffered that a close error could lose
		httputil.Files(s.staticFS).ServeHTTP(w, r)
		return
	}
	s.serveStaticFile(w, r, "index.html")
}

// handleStaticFile returns a handler that serves a specific static file.
func (s *Server) handleStaticFile(name string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.serveStaticFile(w, r, name)
	}
}

// serveStaticFile serves a named file from the static filesystem.
func (s *Server) serveStaticFile(w http.ResponseWriter, r *http.Request, name string) {
	f, err := s.staticFS.Open(name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()

	stat, err := f.Stat()
	if err != nil {
		http.NotFound(w, r)
		return
	}

	// http.ServeContent handles Content-Type, caching, range requests
	rs, _ := f.(io.ReadSeeker)
	http.ServeContent(w, r, name, stat.ModTime(), rs)
}

// Start starts the server and all components
func (s *Server) Start(ctx context.Context) error {
	if s.started {
		return errors.New("server already started")
	}
	s.started = true

	s.log.Info().
		Str("addr", s.config.ListenAddr).
		Str("wotan", s.config.WotanAddr).
		Msg("starting dashboard backend")
	if s.config.WotanAbsent {
		// The one line about it: nothing below connects, subscribes or retries.
		s.log.Info().Str("setting", EnvWotan+"="+WotanAbsentValue).
			Msg("Wotan absent by configuration: no client and no subscription; events, eBPF flows, traces, health persistence, log forwarding, discovery and health reports are off on this host")
	}

	// Register Kingdom services with the health monitor: its 15 s round is
	// the one poller (ADR-147 Phase 13; metrics come from VictoriaMetrics).
	// On a host that says it has no bus the default "wotan" target is left
	// out: it would be unhealthy for ever and hold the dashboard at
	// "unhealthy" (as the default gateway target did). A services file that
	// names a Wotan is followed.
	var noDefault []string
	if s.config.WotanAbsent {
		noDefault = []string{"wotan"}
	}
	s.healthMonitor.RegisterKingdomServices(s.config.ServiceEndpoints, noDefault...)
	// A module's health targets follow its switch (ADR-149): read from
	// /run/unheaded/modules at start and every 30 s.
	go s.syncModuleTargets(ctx, moduleSyncInterval)

	// Start WebSocket server
	if err := s.wsServer.Start(ctx); err != nil {
		return fmt.Errorf("start websocket server: %w", err)
	}

	// Start health monitor
	if err := s.healthMonitor.Start(ctx); err != nil {
		return fmt.Errorf("start health monitor: %w", err)
	}

	// Akira's health reports into The Well (service_health_current and
	// _transitions), when The Well is connected. Its own stream, not the
	// UI event stream: every check of every service would flood the page.
	s.startWell(ctx)

	// Start event streamer
	if err := s.eventStreamer.Start(ctx); err != nil {
		s.log.Warn().Err(err).Msg("event streamer start failed, continuing without wotan")
	}

	// Start eBPF ingestor if configured
	if s.ebpfIngestor != nil {
		if err := s.ebpfIngestor.Start(ctx); err != nil {
			s.log.Warn().Err(err).Msg("ebpf ingestor start failed")
		} else {
			s.log.Info().Msg("ebpf ingestor started — real eBPF events active")
		}
	}

	// Start broadcasters
	s.wg.Add(3) // health + events + traces
	go s.broadcastHealthUpdates(ctx)
	go s.broadcastEvents(ctx)
	go s.broadcastTraceEvents(ctx)

	// Start eBPF event broadcaster if ingestor is active
	if s.ebpfIngestor != nil {
		s.wg.Add(1)
		go s.broadcastEBPFEvents(ctx)
	}

	// Start metrics updater
	s.wg.Add(1)
	go s.updateMetrics(ctx)

	// Findings register metrics (ADR-098), when the catalog is configured
	if s.complianceMetrics != nil {
		s.wg.Add(1)
		go s.refreshComplianceMetrics(ctx)
	}

	// Start HTTP server
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		if err := utls.ListenAndServe(s.httpServer); err != nil && err != http.ErrServerClosed {
			s.log.Error().Err(err).Msg("http server error")
		}
	}()

	s.log.Info().Msg("dashboard backend started")
	return nil
}

// broadcastHealthUpdates broadcasts health status changes
func (s *Server) broadcastHealthUpdates(ctx context.Context) {
	defer s.wg.Done()

	s.healthMonitor.OnStatusChange(func(event health.HealthEvent) {
		// Broadcast to main WebSocket
		data, err := json.Marshal(map[string]interface{}{
			"type": "health_update",
			"data": event,
		})
		if err != nil {
			s.log.Error().Err(err).Msg("marshal health event failed")
			return
		}
		s.wsServer.Broadcast(data)

		// Also broadcast to stream subscribers
		streamMsg := &StreamMessage{
			Type:      "health",
			Service:   event.Service,
			Timestamp: event.Timestamp,
			Data:      event,
		}
		s.broadcastToStream(streamMsg)
	})

	<-ctx.Done()
}

// broadcastEvents broadcasts events to WebSocket clients
func (s *Server) broadcastEvents(ctx context.Context) {
	defer s.wg.Done()

	s.eventStreamer.AddListener(func(event events.Event) {
		// Broadcast to main WebSocket
		data, err := json.Marshal(map[string]interface{}{
			"type": "event",
			"data": event,
		})
		if err != nil {
			s.log.Error().Err(err).Msg("marshal event failed")
			return
		}
		s.wsServer.Broadcast(data)

		// Also broadcast to stream subscribers
		streamMsg := &StreamMessage{
			Type:      "event",
			Service:   event.Source,
			Timestamp: event.Timestamp,
			Data:      event,
		}
		s.broadcastToStream(streamMsg)
	})

	<-ctx.Done()
}

// updateMetrics periodically updates server metrics
func (s *Server) updateMetrics(ctx context.Context) {
	defer s.wg.Done()

	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-s.shutdown:
			return
		case <-ticker.C:
			s.wsConnections.Set(float64(s.wsServer.ConnectionCount()))

			s.streamSubsMu.RLock()
			s.streamClients.Set(float64(len(s.streamSubs)))
			s.streamSubsMu.RUnlock()
		}
	}
}

// handleHealth handles health check requests
func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	httputil.WriteJSON(w, http.StatusOK, map[string]string{
		"status": "healthy",
	})
}

// handleAPIMetrics handles GET /api/v1/metrics: per service, its request
// rate, 5xx rate, p50 and p99 (ms), memory and CPU, from VictoriaMetrics.
func (s *Server) handleAPIMetrics(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	rows, err := s.vmServiceRows(r.Context())
	if err != nil {
		writeVictoriaDown(w)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]interface{}{
		"timestamp": time.Now(),
		"services":  rows,
	})
}

// handleMetricsSummary handles GET /api/v1/metrics/summary: the summary
// cards' rates and quantiles from VictoriaMetrics, plus this dashboard's
// own live clients.
func (s *Server) handleMetricsSummary(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	sum, err := s.vmSummary(r.Context())
	if err != nil {
		writeVictoriaDown(w)
		return
	}
	s.streamSubsMu.RLock()
	streams := len(s.streamSubs)
	s.streamSubsMu.RUnlock()
	sum.DashboardClients = s.wsServer.ConnectionCount() + streams

	// Encode before writing the status: a failed encode must be a 500, not
	// a 200 with an empty body.
	body, err := json.Marshal(sum)
	if err != nil {
		http.Error(w, "encode summary", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body) // #nosec G104 -- status committed; a failed write means the client left
}

// metricNameRe and labelNameRe are PromQL's identifier rules; a query names
// a series by them and nothing else reaches the PromQL text.
var (
	metricNameRe = regexp.MustCompile(`^[a-zA-Z_:][a-zA-Z0-9_:]{0,199}$`)
	labelNameRe  = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]{0,99}$`)
)

// maxQueryLabels bounds a /api/v1/metrics/query selector.
const maxQueryLabels = 16

// selector builds name{k="v",...} with each value escaped as a PromQL
// string; an invalid name or label is an error.
func selector(name string, labels map[string]string) (string, error) {
	if !metricNameRe.MatchString(name) {
		return "", fmt.Errorf("invalid metric name %q", name)
	}
	if len(labels) > maxQueryLabels {
		return "", fmt.Errorf("more than %d labels", maxQueryLabels)
	}
	keys := make([]string, 0, len(labels))
	for k := range labels {
		if !labelNameRe.MatchString(k) {
			return "", fmt.Errorf("invalid label name %q", k)
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString(name)
	b.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(strconv.Quote(labels[k]))
	}
	b.WriteByte('}')
	return b.String(), nil
}

// handleMetricsQuery handles POST /api/v1/metrics/query: one series by
// name and labels, since a time, read from VictoriaMetrics.
func (s *Server) handleMetricsQuery(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var query struct {
		Name          string            `json:"name"`
		Labels        map[string]string `json:"labels"`
		Since         string            `json:"since"`
		SinceDuration string            `json:"since_duration"`
	}

	// SECURITY: Enforce body size limit (1MB) to prevent denial-of-service
	if err := json.NewDecoder(io.LimitReader(r.Body, 1*1024*1024)).Decode(&query); err != nil {
		http.Error(w, fmt.Sprintf("invalid request: %v", err), http.StatusBadRequest)
		return
	}

	now := time.Now()
	var since time.Time
	if query.SinceDuration != "" {
		dur, err := time.ParseDuration(query.SinceDuration)
		if err != nil || dur <= 0 {
			http.Error(w, "invalid duration", http.StatusBadRequest)
			return
		}
		since = now.Add(-dur)
	} else if query.Since != "" {
		var err error
		since, err = time.Parse(time.RFC3339, query.Since)
		if err != nil {
			http.Error(w, fmt.Sprintf("invalid time: %v", err), http.StatusBadRequest)
			return
		}
	} else {
		since = now.Add(-1 * time.Hour)
	}
	if since.After(now) || now.Sub(since) > 7*24*time.Hour {
		http.Error(w, "since must be within the last 7 days", http.StatusBadRequest)
		return
	}
	sel, err := selector(query.Name, query.Labels)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if s.vm == nil {
		writeVictoriaDown(w)
		return
	}
	// About 240 points whatever the span, never under the 15 s scrape.
	step := max(now.Sub(since)/240, 15*time.Second)
	series, err := s.vm.Range(r.Context(), sel, since, now, step)
	if err != nil {
		s.log.Debug().Err(err).Str("query", sel).Msg("victoriametrics range query failed")
		writeVictoriaDown(w)
		return
	}
	type point struct {
		Timestamp time.Time `json:"timestamp"`
		Value     float64   `json:"value"`
	}
	type result struct {
		Name    string            `json:"name"`
		Labels  map[string]string `json:"labels"`
		Samples []point           `json:"samples"`
	}
	results := make([]result, 0, len(series))
	for _, sr := range series {
		res := result{Name: query.Name, Labels: sr.Metric, Samples: make([]point, 0, len(sr.Points))}
		for _, p := range sr.Points {
			if finite(p.Value) != nil {
				res.Samples = append(res.Samples, point{p.Time, p.Value})
			}
		}
		results = append(results, res)
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]interface{}{
		"results": results,
		"count":   len(results),
	})
}

// handleServices handles GET /api/v1/services - service status list
func (s *Server) handleServices(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.handleServicesGet(w, r)
	case http.MethodPost:
		s.handleServicesPost(w, r)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleServicesGet returns all services with health and config data.
func (s *Server) handleServicesGet(w http.ResponseWriter, r *http.Request) {
	systemHealth := s.healthMonitor.GetSystemHealth()
	configs := s.configLoader.GetAllConfigs()

	services := make([]map[string]interface{}, 0, len(systemHealth.Services))
	for name, svc := range systemHealth.Services {
		service := map[string]interface{}{
			"name":                  name,
			"status":                svc.Status,
			"last_check":            svc.LastCheck,
			"uptime_percent":        svc.UptimePercent,
			"consecutive_successes": svc.ConsecutiveSuccesses,
			"consecutive_failures":  svc.ConsecutiveFailures,
			"average_latency_ms":    svc.AverageLatency.Milliseconds(),
		}

		// Merge config data if available
		if cfg, ok := configs[name]; ok {
			service["config"] = cfg
		}

		services = append(services, service)
	}

	// Also include services that have configs but aren't in health yet
	for name, cfg := range configs {
		found := false
		for _, svc := range services {
			if svc["name"] == name {
				found = true
				break
			}
		}
		if !found {
			services = append(services, map[string]interface{}{
				"name":   name,
				"status": "unknown",
				"config": cfg,
			})
		}
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]interface{}{
		"services":       services,
		"total":          len(services),
		"healthy":        systemHealth.HealthyCount,
		"degraded":       systemHealth.DegradedCount,
		"unhealthy":      systemHealth.UnhealthyCount,
		"overall_status": systemHealth.Status,
		"updated_at":     time.Now(),
	})
}

// maxServiceConfigBody is far more than a service's configuration takes.
const maxServiceConfigBody = 256 << 10

// handleServicesPost creates a new service config via POST.
func (s *Server) handleServicesPost(w http.ResponseWriter, r *http.Request) {
	var cfg discovery.ServiceConfig
	if code, err := httputil.ReadJSON(w, r, maxServiceConfigBody, &cfg); err != nil {
		http.Error(w, fmt.Sprintf("invalid request body: %v", err), code)
		return
	}

	if err := discovery.ValidateConfig(&cfg); err != nil {
		http.Error(w, fmt.Sprintf("validation failed: %v", err), http.StatusUnprocessableEntity)
		return
	}

	// Check for duplicate
	if existing := s.configLoader.GetConfig(cfg.Service.Name); existing != nil {
		http.Error(w, fmt.Sprintf("service %q already exists", cfg.Service.Name), http.StatusConflict)
		return
	}

	s.configLoader.UpdateConfig(cfg.Service.Name, &cfg)

	httputil.WriteJSON(w, http.StatusCreated, map[string]interface{}{
		"service": cfg.Service.Name,
		"status":  "created",
	})
}

// handleServiceByName handles GET/PUT/DELETE /api/v1/services/{name}
func (s *Server) handleServiceByName(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Path[len("/api/v1/services/"):]
	// Strip trailing path segments (for sub-resources like /config, /restart)
	if idx := strings.Index(name, "/"); idx > 0 {
		name = name[:idx]
	}
	if name == "" {
		http.Error(w, "service name required", http.StatusBadRequest)
		return
	}

	switch r.Method {
	case http.MethodGet:
		s.handleServiceByNameGet(w, r, name)
	case http.MethodPut:
		s.handleServiceByNamePut(w, r, name)
	case http.MethodDelete:
		s.handleServiceByNameDelete(w, r, name)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleServiceByNameGet(w http.ResponseWriter, r *http.Request, name string) {
	result := map[string]interface{}{
		"name": name,
	}

	// Get health
	svcHealth, err := s.healthMonitor.GetServiceHealth(name)
	if err == nil {
		result["health"] = svcHealth
	}

	// Its metrics row, from VictoriaMetrics when it answers (the service
	// view is still served from the health monitor when it does not).
	if rows, err := s.vmServiceRows(r.Context()); err == nil && rows[name] != nil {
		result["metrics"] = rows[name]
	}

	// Get config
	if cfg := s.configLoader.GetConfig(name); cfg != nil {
		result["config"] = cfg
	}

	// If we have neither health nor config, the service doesn't exist
	if _, hasHealth := result["health"]; !hasHealth {
		if _, hasCfg := result["config"]; !hasCfg {
			http.Error(w, "service not found", http.StatusNotFound)
			return
		}
	}

	httputil.WriteJSON(w, http.StatusOK, result)
}

func (s *Server) handleServiceByNamePut(w http.ResponseWriter, r *http.Request, name string) {
	var cfg discovery.ServiceConfig
	if code, err := httputil.ReadJSON(w, r, maxServiceConfigBody, &cfg); err != nil {
		http.Error(w, fmt.Sprintf("invalid request body: %v", err), code)
		return
	}

	// Ensure the name in the URL matches the config
	if cfg.Service.Name != "" && cfg.Service.Name != name {
		http.Error(w, "service name in URL and body must match", http.StatusBadRequest)
		return
	}
	cfg.Service.Name = name

	if err := discovery.ValidateConfig(&cfg); err != nil {
		http.Error(w, fmt.Sprintf("validation failed: %v", err), http.StatusUnprocessableEntity)
		return
	}

	s.configLoader.UpdateConfig(name, &cfg)

	httputil.WriteJSON(w, http.StatusOK, map[string]interface{}{
		"service": name,
		"status":  "updated",
	})
}

func (s *Server) handleServiceByNameDelete(w http.ResponseWriter, _ *http.Request, name string) {
	if !s.configLoader.DeleteConfig(name) {
		http.Error(w, "service not found", http.StatusNotFound)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]interface{}{
		"service": name,
		"status":  "deleted",
	})
}

// handleEvents handles GET /api/v1/events - recent events
func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Parse query parameters
	limitStr := r.URL.Query().Get("limit")
	limit := 100
	if limitStr != "" {
		if l, err := strconv.Atoi(limitStr); err == nil && l > 0 && l <= 1000 {
			limit = l
		}
	}

	eventType := r.URL.Query().Get("type")
	severity := r.URL.Query().Get("severity")
	source := r.URL.Query().Get("source")
	if s.busAbsent(w) {
		return
	}

	filter := &events.EventFilter{
		Limit: limit,
	}

	if eventType != "" {
		filter.Types = []events.EventType{events.EventType(eventType)}
	}
	if severity != "" {
		filter.Severities = []events.Severity{events.Severity(severity)}
	}
	if source != "" {
		filter.Sources = []string{source}
	}

	evts := s.eventStreamer.GetEvents(filter)

	httputil.WriteJSON(w, http.StatusOK, map[string]interface{}{
		"events": evts,
		"count":  len(evts),
	})
}

// handleEventsSummary handles GET /api/v1/events/summary
func (s *Server) handleEventsSummary(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	if s.busAbsent(w) {
		return
	}
	summary := s.eventStreamer.GetSummary()

	httputil.WriteJSON(w, http.StatusOK, summary)
}

// handleSystemHealth handles GET /api/v1/health - system health overview
func (s *Server) handleSystemHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	systemHealth := s.healthMonitor.GetSystemHealth()

	httputil.WriteJSON(w, http.StatusOK, systemHealth)
}

// handleServiceHealth handles GET /api/v1/health/{name}
func (s *Server) handleServiceHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	name := r.URL.Path[len("/api/v1/health/"):]
	if name == "" {
		http.Error(w, "service name required", http.StatusBadRequest)
		return
	}

	svcHealth, err := s.healthMonitor.GetServiceHealth(name)
	if err != nil {
		http.Error(w, "service not found", http.StatusNotFound)
		return
	}

	// Get history
	history, _ := s.healthMonitor.GetHistory(name, time.Now().Add(-1*time.Hour))

	httputil.WriteJSON(w, http.StatusOK, map[string]interface{}{
		"health":  svcHealth,
		"history": history,
	})
}

// handleHealthHistory handles GET /api/v1/health/history?service=X&limit=50
// Returns status transition events from Postgres. Falls back to 503 when
// Postgres is not connected.
func (s *Server) handleHealthHistory(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	well := s.well.Load()
	if well == nil {
		httputil.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{
			"error": "health persistence unavailable (Postgres not connected)",
		})
		return
	}

	service := r.URL.Query().Get("service")
	if service == "" {
		http.Error(w, "service query parameter required", http.StatusBadRequest)
		return
	}
	limit := 50
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = n
		}
	}

	history, err := well.bridge.QueryHealthHistory(r.Context(), service, limit)
	if err != nil {
		s.log.Error().Err(err).Str("service", service).Msg("health history query failed")
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]interface{}{
		"service":     service,
		"transitions": history,
		"count":       len(history),
	})
}

// handleFlows handles GET /api/v1/flows - active network flows
func (s *Server) handleFlows(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	w.Header().Set("Content-Type", "application/json")

	// Return real eBPF flow data when ingestor is active
	if s.ebpfIngestor != nil {
		flows := s.ebpfIngestor.FlowGraph().GetActiveFlows()
		endpoints, portNames := s.nameFlows(r.Context(), flows)
		stats := s.ebpfIngestor.FlowGraph().Stats()
		httputil.WriteJSON(w, http.StatusOK, map[string]interface{}{
			"source":       "ebpf",
			"active_flows": flows,
			"names":        endpoints,
			"port_names":   portNames,
			"stats":        stats,
			"ws_endpoint":  "/ws",
		})
		return
	}

	if s.busAbsent(w) {
		return
	}
	// eBPF ingestor not active
	httputil.WriteJSON(w, http.StatusServiceUnavailable, map[string]interface{}{
		"error":  "ebpf ingestor not active",
		"detail": "Start trace-collector with --wotan-grpc-addr to enable eBPF flow data.",
	})
}

// nameWait is how long a flows answer waits for names not known yet; one that
// comes later is in the next answer.
const nameWait = 500 * time.Millisecond

// nameFlows names every endpoint of flows, and every port of theirs that has
// a name (ADR-161).
func (s *Server) nameFlows(ctx context.Context, flows []ebpfPkg.ActiveFlow) (map[string]names.Name, map[int]string) {
	portNames := map[int]string{}
	addrs := make([]string, 0, 2*len(flows))
	for _, f := range flows {
		addrs = append(addrs, f.Key.SrcAddr, f.Key.DstAddr)
		for _, p := range []int{int(f.Key.SrcPort), int(f.Key.DstPort)} {
			if n := ports.Name(p); n != "" {
				portNames[p] = n
			}
		}
	}
	if s.config.Names == nil {
		return map[string]names.Name{}, portNames
	}
	ctx, cancel := context.WithTimeout(ctx, nameWait)
	defer cancel()
	return s.config.Names.Names(ctx, addrs), portNames
}

// handleStats handles GET /api/v1/stats - dashboard stats
func (s *Server) handleStats(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	systemHealth := s.healthMonitor.GetSystemHealth()
	var eventStats any = s.eventStreamer.GetStats()
	if s.config.WotanAbsent {
		eventStats = absentPart()
	}

	s.streamSubsMu.RLock()
	streamClients := len(s.streamSubs)
	s.streamSubsMu.RUnlock()

	stats := map[string]interface{}{
		"server": map[string]interface{}{
			"started":        s.started,
			"ws_connections": s.wsServer.ConnectionCount(),
			"stream_clients": streamClients,
			"listen_addr":    s.config.ListenAddr,
		},
		"health": map[string]interface{}{
			"running":        s.healthMonitor.IsRunning(),
			"total_services": systemHealth.TotalServices,
			"healthy":        systemHealth.HealthyCount,
			"degraded":       systemHealth.DegradedCount,
			"unhealthy":      systemHealth.UnhealthyCount,
			"overall_status": systemHealth.Status,
		},
		"events": eventStats,
	}

	httputil.WriteJSON(w, http.StatusOK, stats)
}

// A stream filter names a few types and services: no real one nears these.
const (
	maxStreamFilterEntries = 64
	maxStreamFilterBytes   = 2048
)

// parseStreamFilterList splits one comma-separated filter parameter, or
// reports it too large.
func parseStreamFilterList(raw string) ([]string, bool) {
	if raw == "" {
		return nil, true
	}
	if len(raw) > maxStreamFilterBytes || strings.Count(raw, ",") >= maxStreamFilterEntries {
		return nil, false
	}
	return strings.Split(raw, ","), true
}

// handleStreamWebSocket handles WS /api/v1/stream - real-time metrics stream
func (s *Server) handleStreamWebSocket(w http.ResponseWriter, r *http.Request) {
	// Parse filter query parameters
	types, okTypes := parseStreamFilterList(r.URL.Query().Get("types"))
	services, okServices := parseStreamFilterList(r.URL.Query().Get("services"))
	if !okTypes || !okServices {
		http.Error(w, "stream filter too large", http.StatusBadRequest)
		return
	}
	filter := StreamFilter{Types: types, Services: services, MinLevel: r.URL.Query().Get("min_level")}

	// The WebSocket server upgrades and owns the connection; the filtered
	// subscription lives exactly as long as that connection does.
	s.wsServer.HandleWebSocketWith(w, r, func() func() {
		ch := make(chan *StreamMessage, 256)

		s.streamSubsMu.Lock()
		s.streamSubs[ch] = filter
		s.streamSubsMu.Unlock()

		s.log.Debug().
			Strs("types", filter.Types).
			Strs("services", filter.Services).
			Str("min_level", filter.MinLevel).
			Msg("stream subscriber connected")

		return func() {
			s.streamSubsMu.Lock()
			delete(s.streamSubs, ch)
			s.streamSubsMu.Unlock()
		}
	})
}

// broadcastToStream broadcasts a message to all stream subscribers
//
// It does not also send to the WebSocket: every caller broadcasts there
// itself, and doing both delivered each message to every browser twice.
func (s *Server) broadcastToStream(msg *StreamMessage) {
	s.streamSubsMu.RLock()
	defer s.streamSubsMu.RUnlock()

	for ch, filter := range s.streamSubs {
		if s.matchesStreamFilter(msg, filter) {
			select {
			case ch <- msg:
			default:
				// Channel full, skip
			}
		}
	}
}

// matchesStreamFilter checks if a message matches the stream filter
func (s *Server) matchesStreamFilter(msg *StreamMessage, filter StreamFilter) bool {
	// Filter by type
	if len(filter.Types) > 0 {
		found := false
		for _, t := range filter.Types {
			if t == msg.Type {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}

	// Filter by service
	if len(filter.Services) > 0 && msg.Service != "" {
		found := false
		for _, svc := range filter.Services {
			if svc == msg.Service {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}

	return true
}

// handleTraces handles GET /api/v1/traces - trace data
func (s *Server) handleTraces(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Parse query parameters
	query := &TraceQuery{}

	if svc := r.URL.Query().Get("service"); svc != "" {
		query.ServiceName = svc
	}

	if startStr := r.URL.Query().Get("start_time"); startStr != "" {
		if t, err := time.Parse(time.RFC3339, startStr); err == nil {
			query.StartTime = &t
		}
	}

	if endStr := r.URL.Query().Get("end_time"); endStr != "" {
		if t, err := time.Parse(time.RFC3339, endStr); err == nil {
			query.EndTime = &t
		}
	}

	if minDur := r.URL.Query().Get("min_duration"); minDur != "" {
		if d, err := time.ParseDuration(minDur); err == nil {
			query.MinDuration = d
		}
	}

	if limitStr := r.URL.Query().Get("limit"); limitStr != "" {
		if l, err := strconv.Atoi(limitStr); err == nil {
			query.Limit = l
		}
	}

	if hasError := r.URL.Query().Get("has_error"); hasError == "true" {
		b := true
		query.HasError = &b
	}

	// If trace collector is available, query it
	if s.traceCollector != nil {
		result, err := s.traceCollector.QueryTraces(r.Context(), query)
		if err != nil {
			http.Error(w, fmt.Sprintf("query traces: %v", err), http.StatusInternalServerError)
			return
		}
		httputil.WriteJSON(w, http.StatusOK, result)
		return
	}

	if s.busAbsent(w) {
		return
	}
	// Fallback: return buffered trace events from the traces.* pipeline
	limit := 100
	if query.Limit > 0 && query.Limit <= 1000 {
		limit = query.Limit
	}

	traces := s.traceBuffer.Recent(limit)

	httputil.WriteJSON(w, http.StatusOK, map[string]interface{}{
		"traces":   traces,
		"total":    s.traceBuffer.Count(),
		"has_more": s.traceBuffer.Count() > limit,
		"source":   "pipeline_buffer",
	})
}

// handleTraceByID handles GET /api/v1/traces/{id}
func (s *Server) handleTraceByID(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	traceIDStr := r.URL.Path[len("/api/v1/traces/"):]
	if traceIDStr == "" {
		http.Error(w, "trace ID required", http.StatusBadRequest)
		return
	}

	if s.traceCollector != nil {
		trace, err := s.traceCollector.GetTrace(r.Context(), traceIDStr)
		if err != nil {
			if strings.Contains(err.Error(), "not found") {
				http.Error(w, "trace not found", http.StatusNotFound)
				return
			}
			http.Error(w, fmt.Sprintf("get trace: %v", err), http.StatusInternalServerError)
			return
		}

		httputil.WriteJSON(w, http.StatusOK, trace)
		return
	}

	http.Error(w, "trace collector not available", http.StatusServiceUnavailable)
}

// handleAggregated handles GET /api/v1/aggregated - all aggregated data
func (s *Server) handleAggregated(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Gather aggregated data from all sources
	rows, err := s.vmServiceRows(r.Context())
	if err != nil {
		writeVictoriaDown(w)
		return
	}
	systemHealth := s.healthMonitor.GetSystemHealth()
	var eventSummary any = s.eventStreamer.GetSummary()
	if s.config.WotanAbsent {
		eventSummary = absentPart()
	}

	// Get health aggregator status if available
	var healthAggStatus *SystemHealthStatus
	if s.healthAggregator != nil {
		healthAggStatus = s.healthAggregator.GetSystemHealth()
	}

	aggregated := map[string]interface{}{
		"timestamp": time.Now(),
		"metrics": map[string]interface{}{
			"source":   "victoriametrics",
			"services": rows,
		},
		"health": map[string]interface{}{
			"internal":   systemHealth,
			"aggregated": healthAggStatus,
		},
		"events": eventSummary,
		"stream": map[string]interface{}{
			"ws_connections": s.wsServer.ConnectionCount(),
			"stream_clients": func() int {
				s.streamSubsMu.RLock()
				defer s.streamSubsMu.RUnlock()
				return len(s.streamSubs)
			}(),
		},
	}

	httputil.WriteJSON(w, http.StatusOK, aggregated)
}

// handleAggregatedMetrics handles GET /api/v1/aggregated/metrics
func (s *Server) handleAggregatedMetrics(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	rows, err := s.vmServiceRows(r.Context())
	if err != nil {
		writeVictoriaDown(w)
		return
	}
	result := map[string]interface{}{
		"timestamp": time.Now(),
		"source":    "victoriametrics",
		"services":  rows,
		"summary": map[string]interface{}{
			"total_services": len(rows),
		},
	}

	httputil.WriteJSON(w, http.StatusOK, result)
}

// handleAggregatedHealth handles GET /api/v1/aggregated/health
func (s *Server) handleAggregatedHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Get internal health monitor status
	internalHealth := s.healthMonitor.GetSystemHealth()

	// Get health aggregator status if available
	var healthAggStatus *SystemHealthStatus
	var healthChecks []interface{}
	if s.healthAggregator != nil {
		healthAggStatus = s.healthAggregator.GetSystemHealth()
		healthChecks = s.healthAggregator.GetChecks()
	}

	result := map[string]interface{}{
		"timestamp": time.Now(),
		"internal": map[string]interface{}{
			"status":         internalHealth.Status,
			"total_services": internalHealth.TotalServices,
			"healthy":        internalHealth.HealthyCount,
			"degraded":       internalHealth.DegradedCount,
			"unhealthy":      internalHealth.UnhealthyCount,
			"services":       internalHealth.Services,
		},
		"aggregated_health": map[string]interface{}{
			"status":     healthAggStatus,
			"checks":     healthChecks,
			"registered": len(healthChecks),
		},
		"overall": func() string {
			if internalHealth.UnhealthyCount > 0 {
				return "unhealthy"
			}
			if internalHealth.DegradedCount > 0 {
				return "degraded"
			}
			if internalHealth.HealthyCount == internalHealth.TotalServices && internalHealth.TotalServices > 0 {
				return "healthy"
			}
			return "unknown"
		}(),
	}

	httputil.WriteJSON(w, http.StatusOK, result)
}

// broadcastEBPFEvents listens to the eBPF ingestor and broadcasts events via WebSocket.
// When an ebpf_packet event is received, also emits a packet_flow message so
// the existing canvas visualization renders real eBPF data.
func (s *Server) broadcastEBPFEvents(ctx context.Context) {
	defer s.wg.Done()

	s.ebpfIngestor.OnEvent(func(env ebpfPkg.EventEnvelope) {
		var key *ebpfPkg.FlowKey
		switch e := env.Data.(type) {
		case *ebpfPkg.PacketEvent:
			key = &e.FlowKey
		case *ebpfPkg.FlowEvent:
			key = &e.FlowKey
		}
		if key != nil && s.isViewerFlow(key.SrcAddr, key.SrcPort, key.DstAddr, key.DstPort) {
			s.viewerPacketsDropped.Add(1)
			return
		}
		data, err := json.Marshal(map[string]interface{}{
			"type": "ebpf_" + env.Type,
			"seq":  env.Seq,
			"data": env.Data,
		})
		if err != nil {
			return
		}
		s.wsServer.Broadcast(data)

		// Also send to stream subscribers
		streamMsg := &StreamMessage{
			Type:      "ebpf_" + env.Type,
			Service:   "trace-collector",
			Timestamp: env.Timestamp,
			Data:      env.Data,
		}
		s.broadcastToStream(streamMsg)
	})

	<-ctx.Done()
}

// broadcastTraceEvents pushes traces.* events to the trace buffer and all
// WebSocket clients with type "trace". traces.packet, traces.flow and
// traces.latency arrive through the eBPF ingestor's one subscription
// (ADR-147 Phase 10: one subscriber per topic, fanned out in the process);
// traces.correlated, which the ingestor does not read, through the event
// streamer.
func (s *Server) broadcastTraceEvents(ctx context.Context) {
	defer s.wg.Done()

	if s.ebpfIngestor != nil {
		s.ebpfIngestor.OnMessage(func(topic, payload string, at time.Time) {
			if !strings.HasPrefix(topic, "traces.") {
				return
			}
			s.handleTraceEvent(events.Event{
				Topic:     topic,
				Source:    "trace-collector",
				Timestamp: at,
				Raw:       json.RawMessage(payload),
			})
		})
	}
	s.eventStreamer.AddListener(func(event events.Event) {
		// Only handle traces.* topics
		if !strings.HasPrefix(event.Topic, "traces.") {
			return
		}
		s.handleTraceEvent(event)
	})

	<-ctx.Done()
}

// handleTraceEvent buffers and broadcasts each record of one traces.* message.
func (s *Server) handleTraceEvent(event events.Event) {
	for _, d := range traceRecords(event) {
		if (event.Topic == "traces.packet" || event.Topic == "traces.flow") && s.isViewerTraceEvent(d) {
			s.viewerPacketsDropped.Add(1)
			continue
		}
		one := event
		one.Data = d
		s.publishTrace(s.parseTraceTopicEvent(one))
	}
}

// traceRecords returns the records one traces.* message carries. The
// trace-collector publishes a JSON array (a batch of packets); only
// objects used to be read, so each batch became one trace with every field
// empty, and its packets skipped the viewer filter. Live on east
// 2026-10-23: 1000 of 1000 buffered traces were blank.
//
// A trace_id given as {high, low} (the PacketEvent shape traces.packet
// carries since ADR-147 Phase 10) becomes its 32-digit hex string here,
// decoded as uint64s: through a map[string]interface{} its halves would be
// float64s and lose their low bits.
func traceRecords(event events.Event) []map[string]interface{} {
	raw := bytes.TrimSpace(event.Raw)
	if len(raw) == 0 {
		if event.Data != nil {
			return []map[string]interface{}{event.Data}
		}
		return nil
	}
	var items []json.RawMessage
	switch raw[0] {
	case '[':
		if err := json.Unmarshal(raw, &items); err != nil {
			return nil
		}
	case '{':
		items = []json.RawMessage{raw}
	default:
		return nil
	}
	out := make([]map[string]interface{}, 0, len(items))
	for _, it := range items {
		var d map[string]interface{}
		if json.Unmarshal(it, &d) != nil || d == nil {
			continue
		}
		if _, ok := d["trace_id"].(map[string]interface{}); ok {
			var t struct {
				TraceID ebpfPkg.TraceID `json:"trace_id"`
			}
			if json.Unmarshal(it, &t) == nil {
				d["trace_id"] = t.TraceID.String()
			} else {
				delete(d, "trace_id")
			}
		}
		out = append(out, d)
	}
	return out
}

// publishTrace buffers one trace and sends it to WebSocket and stream clients.
func (s *Server) publishTrace(traceEvt TraceEvent) {
	s.traceBuffer.Add(traceEvt)

	// Broadcast to main WebSocket as "trace" type
	data, err := json.Marshal(map[string]interface{}{
		"type": "trace",
		"data": traceEvt,
	})
	if err != nil {
		s.log.Error().Err(err).Msg("marshal trace event failed")
		return
	}
	s.wsServer.Broadcast(data)

	// Also broadcast to stream subscribers
	streamMsg := &StreamMessage{
		Type:      "trace",
		Service:   "trace-collector",
		Timestamp: time.Unix(0, traceEvt.Timestamp*int64(time.Millisecond)),
		Data:      traceEvt,
	}
	s.broadcastToStream(streamMsg)
}

// isViewerFlow reports whether a packet or flow belongs to one of this dashboard's
// own WebSocket viewers. Those packets are left out of the live view: every
// frame sent to a viewer is a packet the tracer reports, which the dashboard
// then sends as another frame. With one browser open the loop ran the packet
// stream from 3 events/s to the collector's 10,000/s cap (2026-10-18), all of
// it the dashboard watching itself. The flow graph still counts them.
func (s *Server) isViewerFlow(srcAddr string, srcPort uint16, dstAddr string, dstPort uint16) bool {
	if s.wsServer == nil {
		return false
	}
	return s.wsServer.IsClientAddr(net.JoinHostPort(srcAddr, strconv.Itoa(int(srcPort)))) ||
		s.wsServer.IsClientAddr(net.JoinHostPort(dstAddr, strconv.Itoa(int(dstPort))))
}

// isViewerTraceEvent is isViewerFlow for a traces.* event: traces.packet
// carries src_ip/src_port/dst_ip/dst_port, traces.flow a nested flow_key.
func (s *Server) isViewerTraceEvent(d map[string]interface{}) bool {
	srcIP, _ := d["src_ip"].(string)
	dstIP, _ := d["dst_ip"].(string)
	srcPort, _ := d["src_port"].(float64)
	dstPort, _ := d["dst_port"].(float64)
	if fk, ok := d["flow_key"].(map[string]interface{}); ok {
		srcIP, _ = fk["src_addr"].(string)
		dstIP, _ = fk["dst_addr"].(string)
		srcPort, _ = fk["src_port"].(float64)
		dstPort, _ = fk["dst_port"].(float64)
	}
	if srcIP == "" || dstIP == "" {
		return false
	}
	src, srcOK := jsonPort(srcPort)
	dst, dstOK := jsonPort(dstPort)
	return srcOK && dstOK && s.isViewerFlow(srcIP, src, dstIP, dst)
}

// jsonPort reads a port from a decoded JSON number, refusing a value that is
// not one: the conversion alone would wrap it onto some real port.
func jsonPort(v float64) (uint16, bool) {
	if !(v >= 0 && v <= math.MaxUint16) || v != math.Trunc(v) {
		return 0, false
	}
	return uint16(v), true
}

// parseTraceTopicEvent converts an events.Event from a traces.* topic into a TraceEvent.
func (s *Server) parseTraceTopicEvent(event events.Event) TraceEvent {
	te := TraceEvent{
		Timestamp: event.Timestamp.UnixMilli(),
	}

	// Determine event type from topic
	switch event.Topic {
	case "traces.packet":
		te.EventType = "packet"
	case "traces.flow":
		te.EventType = "flow"
	case "traces.latency":
		te.EventType = "latency"
	case "traces.correlated":
		te.EventType = "correlated"
	default:
		te.EventType = "unknown"
	}

	// Extract fields from event data. Each traces.* topic has its own shape
	// (trace-collector publisher.go / correlator.go / main.go):
	//   packet:     the ingestor's PacketEvent: trace_id (hex once traceRecords
	//               read it), flow_key{...}, packet_len; the older flat
	//               shape (src_ip/dst_ip + src_port/dst_port) is still read
	//   flow:       flow_key{src_addr,...,protocol number}, flow_state{state,...}
	//   latency:    latency_ns, flow_key
	//   correlated: forward.five_tuple{SrcIP:[16]byte,...}, rtt_ns
	if event.Data != nil {
		// All zeros is "no trace ID" (packet_marker injects none yet), not
		// one trace every packet belongs to.
		if v, ok := event.Data["trace_id"].(string); ok && strings.Trim(v, "0") != "" {
			te.TraceID = v
		}
		if v, ok := event.Data["src_ip"].(string); ok {
			te.Src = hostPort(v, event.Data["src_port"])
		}
		if v, ok := event.Data["src"].(string); ok && te.Src == "" {
			te.Src = v
		}
		if v, ok := event.Data["dst_ip"].(string); ok {
			te.Dst = hostPort(v, event.Data["dst_port"])
		}
		if v, ok := event.Data["dst"].(string); ok && te.Dst == "" {
			te.Dst = v
		}
		if v, ok := event.Data["protocol"].(string); ok {
			te.Protocol = v
		}
		if v, ok := event.Data["rtt_ns"].(float64); ok {
			te.RTTMs = v / 1e6
		}
		if v, ok := event.Data["rtt_ms"].(float64); ok {
			te.RTTMs = v
		}
		if v, ok := event.Data["latency_ns"].(float64); ok && te.RTTMs == 0 {
			te.RTTMs = v / 1e6
		}
		if v, ok := event.Data["state"].(string); ok {
			te.FlowState = v
		}
		switch fs := event.Data["flow_state"].(type) {
		case string:
			if te.FlowState == "" {
				te.FlowState = fs
			}
		case map[string]interface{}:
			if v, ok := fs["state"].(string); ok && te.FlowState == "" {
				te.FlowState = v
			}
		}
		if v, ok := event.Data["hop_count"].(float64); ok {
			te.HopCount = int(v)
		}
		if v, ok := event.Data["packet_len"].(float64); ok {
			te.PacketLen = int(v)
		}

		// Build src/dst from flow key if present
		if fk, ok := event.Data["flow_key"].(map[string]interface{}); ok {
			if sa, ok := fk["src_addr"].(string); ok {
				te.Src = hostPort(sa, fk["src_port"])
			}
			if da, ok := fk["dst_addr"].(string); ok {
				te.Dst = hostPort(da, fk["dst_port"])
			}
			if p, ok := fk["protocol"].(float64); ok {
				te.Protocol = protocolName(int(p))
			}
		}

		// A correlated flow: the request direction's 5-tuple, whose
		// addresses the collector marshals as 16-byte arrays.
		if fwd, ok := event.Data["forward"].(map[string]interface{}); ok {
			if ft, ok := fwd["five_tuple"].(map[string]interface{}); ok {
				if ip := jsonIP(ft["SrcIP"]); ip != "" {
					te.Src = hostPort(ip, ft["SrcPort"])
				}
				if ip := jsonIP(ft["DstIP"]); ip != "" {
					te.Dst = hostPort(ip, ft["DstPort"])
				}
				if p, ok := ft["Protocol"].(float64); ok {
					te.Protocol = protocolName(int(p))
				}
			}
		}
	}

	// Generate a trace ID if not found in data
	if te.TraceID == "" {
		te.TraceID = fmt.Sprintf("trace-%d", event.Timestamp.UnixNano())
	}

	return te
}

// hostPort joins an address and a JSON port number as host:port (brackets
// for IPv6); with no port it is the address alone.
func hostPort(addr string, port interface{}) string {
	p, ok := port.(float64)
	if !ok || p < 0 || p > 65535 {
		return addr
	}
	return net.JoinHostPort(addr, strconv.Itoa(int(p)))
}

// jsonIP renders a [16]byte address marshalled as a JSON array of numbers
// (IPv4-mapped addresses come out as dotted quads); "" if it is not one.
func jsonIP(v interface{}) string {
	arr, ok := v.([]interface{})
	if !ok || (len(arr) != net.IPv4len && len(arr) != net.IPv6len) {
		return ""
	}
	ip := make(net.IP, len(arr))
	for i, b := range arr {
		f, ok := b.(float64)
		if !ok || f < 0 || f > 255 {
			return ""
		}
		ip[i] = byte(f)
	}
	return ip.String()
}

// protocolName names an IP protocol number as the collector does
// (TraceEntry.ProtocolName).
func protocolName(p int) string {
	switch p {
	case 1:
		return "ICMP"
	case 6:
		return "TCP"
	case 17:
		return "UDP"
	case 58:
		return "ICMPv6"
	default:
		return fmt.Sprintf("proto(%d)", p)
	}
}

// IngestTraceEvent allows external code (e.g. tests) to inject a trace event
// directly into the pipeline without going through Wotan.
func (s *Server) IngestTraceEvent(te TraceEvent) {
	s.traceBuffer.Add(te)

	data, err := json.Marshal(map[string]interface{}{
		"type": "trace",
		"data": te,
	})
	if err != nil {
		return
	}
	s.wsServer.Broadcast(data)

	streamMsg := &StreamMessage{
		Type:      "trace",
		Service:   "trace-collector",
		Timestamp: time.Unix(0, te.Timestamp*int64(time.Millisecond)),
		Data:      te,
	}
	s.broadcastToStream(streamMsg)
}

// GetTraceBuffer returns the trace buffer for testing.
func (s *Server) GetTraceBuffer() *TraceBuffer {
	return s.traceBuffer
}

// handleLatency handles GET /api/v1/latency - latency histogram data
func (s *Server) handleLatency(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	w.Header().Set("Content-Type", "application/json")

	if s.ebpfIngestor == nil {
		// No BPF: each service's HTTP request latency from VictoriaMetrics
		// (the middleware's histogram), one window per service.
		percentiles, err := s.vmLatencyPercentiles(r.Context())
		if err != nil {
			writeVictoriaDown(w)
			return
		}
		if len(percentiles) == 0 {
			httputil.WriteJSON(w, http.StatusOK, map[string]interface{}{
				"message": "No HTTP requests in VictoriaMetrics over the last 5 minutes",
				"data":    nil,
				"source":  "victoriametrics",
			})
			return
		}
		httputil.WriteJSON(w, http.StatusOK, map[string]interface{}{
			"percentiles": percentiles,
			"source":      "victoriametrics",
		})
		return
	}

	// Parse optional operation filter
	op := r.URL.Query().Get("operation")

	if op != "" {
		// Single operation
		latOp := ebpfPkg.LatencyOperation(op)
		windows := s.ebpfIngestor.LatencyHistogram().GetAllPercentiles()
		result, ok := windows[latOp]
		if !ok {
			http.Error(w, "unknown operation", http.StatusBadRequest)
			return
		}
		httputil.WriteJSON(w, http.StatusOK, map[string]interface{}{
			"operation":   op,
			"percentiles": result,
		})
		return
	}

	// All operations, plus "combined": each window's percentiles over every
	// operation's samples together (the page's global numbers).
	lh := s.ebpfIngestor.LatencyHistogram()
	stats := lh.Stats()
	combined := make([]ebpfPkg.PercentileResult, 0, len(stats.Windows))
	for _, win := range stats.Windows {
		combined = append(combined, lh.GetCombinedPercentiles(win))
	}
	out := map[string]interface{}{
		"percentiles": lh.GetAllPercentiles(),
		"combined":    combined,
		"stats":       stats,
	}
	// What is missing from the numbers, or cannot be in them. Without
	// VictoriaMetrics the page does not say.
	// The page asks every 3 s and has the numbers already: no long wait for
	// this.
	ctx, cancel := context.WithTimeout(r.Context(), time.Second)
	defer cancel()
	var mu sync.Mutex
	var wg sync.WaitGroup
	for key, promql := range map[string]string{"dropped_per_second": qLatencyDropped, "lost_per_second": qLatencyLost, "measured": qLatencyMeasured} {
		wg.Go(func() {
			v, err := s.vmBy(ctx, promql, "operation")
			if err != nil {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			out[key] = v
		})
	}
	wg.Wait()
	httputil.WriteJSON(w, http.StatusOK, out)
}

// handleEBPFStats handles GET /api/v1/ebpf/stats - eBPF program statistics
func (s *Server) handleEBPFStats(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	w.Header().Set("Content-Type", "application/json")

	if s.ebpfIngestor == nil {
		if s.config.WotanAbsent { // the page's "inactive" shape, with the reason
			httputil.WriteJSON(w, http.StatusOK, map[string]interface{}{
				"active":  false,
				"wotan":   WotanAbsentValue,
				"message": wotanAbsentDetail,
			})
			return
		}
		httputil.WriteJSON(w, http.StatusOK, map[string]interface{}{
			"active":  false,
			"message": "eBPF ingestor not active. Start trace-collector to get real stats.",
		})
		return
	}

	stats := s.ebpfIngestor.Stats()
	httputil.WriteJSON(w, http.StatusOK, map[string]interface{}{
		"active":                 true,
		"stats":                  stats,
		"viewer_packets_dropped": s.viewerPacketsDropped.Load(),
	})
}

// handleEBPFEvents handles GET /api/v1/ebpf/events - recent eBPF events
func (s *Server) handleEBPFEvents(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	w.Header().Set("Content-Type", "application/json")

	if s.ebpfIngestor == nil {
		if s.busAbsent(w) {
			return
		}
		httputil.WriteJSON(w, http.StatusOK, map[string]interface{}{
			"events": []interface{}{},
			"count":  0,
		})
		return
	}

	limitStr := r.URL.Query().Get("limit")
	limit := 100
	if limitStr != "" {
		if l, err := strconv.Atoi(limitStr); err == nil && l > 0 && l <= 1000 {
			limit = l
		}
	}

	// after_seq pages: without it every poll re-sent the newest 100 and the
	// UI counted and listed them again each time.
	var afterSeq uint64
	if v := r.URL.Query().Get("after_seq"); v != "" {
		n, err := strconv.ParseUint(v, 10, 64)
		if err != nil {
			http.Error(w, "after_seq must be a non-negative integer", http.StatusBadRequest)
			return
		}
		afterSeq = n
	}

	events, lastSeq := s.ebpfIngestor.EventsSince(afterSeq, limit)
	if events == nil {
		events = []ebpfPkg.EventEnvelope{}
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]interface{}{
		"events":   events,
		"count":    len(events),
		"last_seq": lastSeq,
	})
}

// SetTraceCollector sets the trace collector for the server
func (s *Server) SetTraceCollector(collector TraceCollector) {
	s.traceCollector = collector
}

// SetHealthAggregator sets the health aggregator for the server
func (s *Server) SetHealthAggregator(aggregator HealthAggregator) {
	s.healthAggregator = aggregator
}

// RegisterHealthCheck registers a health check with the health aggregator
func (s *Server) RegisterHealthCheck(check interface{}) error {
	if s.healthAggregator == nil {
		return errors.New("health aggregator not initialized")
	}
	return s.healthAggregator.RegisterCheck(check)
}

// Shutdown gracefully shuts down the server
func (s *Server) Shutdown(ctx context.Context) error {
	var shutdownErr error

	s.shutdownOnce.Do(func() {
		s.log.Info().Msg("shutting down dashboard backend")
		close(s.shutdown)
		s.logs.Close()
		if s.bff != nil {
			s.bff.Close()
		}

		// Close stream subscriptions
		s.streamSubsMu.Lock()
		for ch := range s.streamSubs {
			close(ch)
			delete(s.streamSubs, ch)
		}
		s.streamSubsMu.Unlock()

		// Shutdown HTTP server
		if err := s.httpServer.Shutdown(ctx); err != nil {
			s.log.Error().Err(err).Msg("http server shutdown error")
			shutdownErr = err
		}

		// Shutdown WebSocket server
		if err := s.wsServer.Shutdown(ctx); err != nil {
			s.log.Error().Err(err).Msg("websocket server shutdown error")
			if shutdownErr == nil {
				shutdownErr = err
			}
		}

		// Stop health monitor
		if err := s.healthMonitor.Stop(); err != nil {
			s.log.Error().Err(err).Msg("health monitor stop error")
		}

		// Stop event streamer
		if err := s.eventStreamer.Stop(); err != nil {
			s.log.Error().Err(err).Msg("event streamer stop error")
		}

		// Close health aggregator if set
		if s.healthAggregator != nil {
			if err := s.healthAggregator.Close(); err != nil {
				s.log.Error().Err(err).Msg("health aggregator close error")
			}
		}

		// Close Postgres connection (The Well)
		if well := s.well.Swap(nil); well != nil {
			if err := well.db.Close(); err != nil {
				s.log.Error().Err(err).Msg("postgres (well) close error")
			} else {
				s.log.Info().Msg("Postgres (The Well) connection closed")
			}
		}

		// Wait for goroutines
		done := make(chan struct{})
		go func() {
			s.wg.Wait()
			close(done)
		}()

		select {
		case <-done:
			s.log.Info().Msg("dashboard backend shutdown complete")
		case <-ctx.Done():
			if shutdownErr == nil {
				shutdownErr = ctx.Err()
			}
			s.log.Error().Err(shutdownErr).Msg("dashboard backend shutdown timeout")
		}
	})

	return shutdownErr
}

// GetWebSocketServer returns the WebSocket server
func (s *Server) GetWebSocketServer() *websocket.Server {
	return s.wsServer
}

// GetHealthMonitor returns the health monitor
func (s *Server) GetHealthMonitor() *health.Monitor {
	return s.healthMonitor
}

// GetEventStreamer returns the event streamer
func (s *Server) GetEventStreamer() *events.Streamer {
	return s.eventStreamer
}

// GetTraceCollector returns the trace collector
func (s *Server) GetTraceCollector() TraceCollector {
	return s.traceCollector
}

// GetHealthAggregator returns the health aggregator
func (s *Server) GetHealthAggregator() HealthAggregator {
	return s.healthAggregator
}

// --- S47: Service Config Management Endpoints ---

// handleServiceConfig handles GET/PUT /api/v1/services/config/{name}
// Returns or updates the YAML config for a service.
func (s *Server) handleServiceConfig(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/api/v1/services/config/")
	name = strings.TrimSuffix(name, "/")
	if name == "" {
		http.Error(w, "service name required", http.StatusBadRequest)
		return
	}

	switch r.Method {
	case http.MethodGet:
		cfg := s.configLoader.GetConfig(name)
		if cfg == nil {
			http.Error(w, "service config not found", http.StatusNotFound)
			return
		}

		yamlBytes, err := discovery.MarshalConfig(cfg)
		if err != nil {
			http.Error(w, fmt.Sprintf("failed to marshal config: %v", err), http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/x-yaml")
		_, _ = w.Write(yamlBytes) // #nosec G705 -- response is application/x-yaml and X-Content-Type-Options: nosniff is set by withSecurityHeaders

	case http.MethodPut:
		// This replaced the dashboard's in-memory copy and answered
		// "config_updated": nothing persisted it and no service read it.
		http.Error(w, "read-only: service configs come from their files; the dashboard only shows them", http.StatusMethodNotAllowed)

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleInfrastructure handles GET /api/v1/infrastructure
// Returns how many services are configured, how many of them are healthy and
// their tiers. The container runtime, the network and the host's resources are
// not measured here, so they are not in the answer.
func (s *Server) handleInfrastructure(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	systemHealth := s.healthMonitor.GetSystemHealth()
	configs := s.configLoader.GetAllConfigs()

	// Count services by tier
	tierCounts := map[string]int{
		"control":        0,
		"infrastructure": 0,
		"presentation":   0,
		"application":    0,
	}
	for _, cfg := range configs {
		tierCounts[cfg.Deployment.Tier]++
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]interface{}{
		"total_services":   len(configs),
		"healthy_services": systemHealth.HealthyCount,
		"tier_breakdown":   tierCounts,
		"updated_at":       time.Now(),
	})
}

// handleInfraContainers handles GET /api/v1/infrastructure/containers
// Returns information about running containers/services with their resource usage.
func (s *Server) handleInfraContainers(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	configs := s.configLoader.GetAllConfigs()
	systemHealth := s.healthMonitor.GetSystemHealth()

	containers := make([]map[string]interface{}, 0, len(configs))
	for name, cfg := range configs {
		container := map[string]interface{}{
			"name":           name,
			"image":          fmt.Sprintf("unheaded:%s-%s", name, cfg.Service.Version),
			"tier":           cfg.Deployment.Tier,
			"port":           cfg.Network.Port,
			"protocol":       cfg.Network.Protocol,
			"replicas":       cfg.Deployment.Replicas,
			"restart_policy": cfg.Deployment.RestartPolicy,
			"binary":         cfg.Runtime.Binary,
		}

		// Add health status if available
		if svc, ok := systemHealth.Services[name]; ok {
			container["status"] = svc.Status
			container["uptime_percent"] = svc.UptimePercent
		} else {
			container["status"] = "unknown"
		}

		containers = append(containers, container)
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]interface{}{
		"containers": containers,
		"total":      len(containers),
		"updated_at": time.Now(),
	})
}

// GetConfigLoader returns the service config loader.
func (s *Server) GetConfigLoader() *discovery.ServiceConfigLoader {
	return s.configLoader
}

// DiskInfo represents a single filesystem mount.
type DiskInfo struct {
	Mount      string  `json:"mount"`
	Filesystem string  `json:"filesystem"`
	SizeBytes  uint64  `json:"size_bytes"`
	UsedBytes  uint64  `json:"used_bytes"`
	AvailBytes uint64  `json:"avail_bytes"`
	UsePercent float64 `json:"use_percent"`
}

// NetConnections summarizes TCP connection states.
type NetConnections struct {
	Established int `json:"established"`
	TimeWait    int `json:"time_wait"`
	CloseWait   int `json:"close_wait"`
}

// handleHosts returns system metrics for known Kingdom hosts.
func (s *Server) handleHosts(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	type HostInfo struct {
		ID            string  `json:"id"`
		Addr          string  `json:"addr"`
		Type          string  `json:"type"`
		Online        bool    `json:"online"`
		CPUPercent    float64 `json:"cpu_percent"`
		CPUCount      int     `json:"cpu_count"`
		MemoryTotal   uint64  `json:"memory_total"`
		MemoryUsed    uint64  `json:"memory_used"`
		MemoryPercent float64 `json:"memory_percent"`
		Load1m        float64 `json:"load_1m"`
		Load5m        float64 `json:"load_5m"`
		Load15m       float64 `json:"load_15m"`
		Goroutines    int     `json:"goroutines"`
		UptimeSeconds float64 `json:"uptime_seconds"`
		// Extended system metrics
		SwapTotal     uint64         `json:"swap_total"`
		SwapUsed      uint64         `json:"swap_used"`
		SwapPercent   float64        `json:"swap_percent"`
		Disks         []DiskInfo     `json:"disks"`
		NetConns      NetConnections `json:"net_connections"`
		ProcessTotal  int            `json:"process_total"`
		ProcessZombie int            `json:"process_zombie"`
		Hostname      string         `json:"hostname"`
		Kernel        string         `json:"kernel"`
	}

	hosts := make([]HostInfo, len(s.hosts))
	var asked sync.WaitGroup // the huginns, all at once: each may take its 2 s

	for i, h := range s.hosts {
		hosts[i] = HostInfo{
			ID:   h.ID,
			Addr: h.Addr,
			Type: h.Type,
		}
		info := &hosts[i]

		if h.MetricsURL == "" {
			// Local host — read from /proc directly
			info.Online = true
			info.Goroutines = runtime.NumGoroutine()
			info.UptimeSeconds = readSystemUptime()
			info.Hostname = hostHostname()

			// Kernel
			if data, err := os.ReadFile(procRoot + "/version"); err == nil { // #nosec G304 -- procfs path from the operator-set HOST_PROC env var, validated at startup
				fields := strings.Fields(string(data))
				if len(fields) >= 3 {
					info.Kernel = fields[2]
				}
			}

			// CPU from /proc/stat
			info.CPUPercent = readLocalCPUPercent()

			// Memory + swap from /proc/meminfo
			memInfo := readLocalMemInfo()
			info.MemoryTotal = memInfo.memTotal
			info.MemoryUsed = memInfo.memUsed
			info.MemoryPercent = memInfo.memPercent
			info.SwapTotal = memInfo.swapTotal
			info.SwapUsed = memInfo.swapUsed
			info.SwapPercent = memInfo.swapPercent

			// Load from /proc/loadavg
			info.Load1m, info.Load5m, info.Load15m = readLocalLoadAvg()

			// Disk usage
			info.Disks = readLocalDisks()

			// Network connections
			info.NetConns = readLocalNetConnections()

			// Process counts
			info.ProcessTotal, info.ProcessZombie = readLocalProcessCounts()
		} else {
			// huginn — fetch its /host-summary JSON: real bare-metal metrics
			// (every disk/partition, real process & connection counts, hostname).
			asked.Go(func() {
				ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
				defer cancel()
				body, err := fetchURL(ctx, h.MetricsURL)
				if err != nil {
					return
				}
				online := json.Unmarshal([]byte(body), info) == nil
				// Which host it is, is said here, not by its answer.
				info.ID, info.Addr, info.Type, info.Online = h.ID, h.Addr, h.Type, online
			})
		}
	}
	asked.Wait()

	httputil.WriteJSON(w, http.StatusOK, map[string]interface{}{
		"hosts": hosts,
	})
}

// procRoot is the procfs the host-metrics readers use. In a container, mount
// the host's /proc and set HOST_PROC=/host/proc so the dashboard reports the
// bare-metal host's health (hostname, process/connection counts) rather than
// the container's namespaced view. Defaults to /proc.
var procRoot = resolveProcRoot()

func resolveProcRoot() string {
	// HOST_PROC is an operator-set deployment variable naming the procfs mount
	// (e.g. /host/proc when running containerised). It is read once at startup
	// from the process environment, never from a request, so it is not
	// attacker-controlled in the G703 sense.
	if p := os.Getenv("HOST_PROC"); p != "" {
		if fi, err := os.Stat(p); err == nil && fi.IsDir() { // #nosec G703 -- operator-set env var, read at startup
			return p
		}
	}
	return "/proc"
}

// hostHostname returns the bare-metal host's hostname (via procRoot), falling
// back to the container hostname if the host procfs isn't mounted.
func hostHostname() string {
	// Host's /etc/hostname is a plain file — unlike /proc/sys/kernel/hostname,
	// which is UTS-namespaced and returns the container's name even via host /proc.
	for _, p := range []string{"/host/etc/hostname", procRoot + "/sys/kernel/hostname"} {
		if data, err := os.ReadFile(p); err == nil { // #nosec G304 -- procfs path from the operator-set HOST_PROC env var, validated at startup
			if h := strings.TrimSpace(string(data)); h != "" {
				return h
			}
		}
	}
	h, _ := os.Hostname()
	return h
}

// readLocalCPUPercent reads aggregate CPU usage from <procRoot>/stat.
// Returns percentage of non-idle CPU time.
func readLocalCPUPercent() float64 {
	f, err := os.Open(procRoot + "/stat") // #nosec G304 -- procfs path from the operator-set HOST_PROC env var, validated at startup
	if err != nil {
		return 0
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "cpu ") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 8 {
			return 0
		}
		var vals [7]float64
		for i := 0; i < 7 && i+1 < len(fields); i++ {
			v, _ := strconv.ParseFloat(fields[i+1], 64)
			vals[i] = v
		}
		// user, nice, system, idle, iowait, irq, softirq
		total := vals[0] + vals[1] + vals[2] + vals[3] + vals[4] + vals[5] + vals[6]
		idle := vals[3] + vals[4]
		if total == 0 {
			return 0
		}
		return (total - idle) / total * 100
	}
	return 0
}

// memInfoResult holds parsed /proc/meminfo values.
type memInfoResult struct {
	memTotal    uint64
	memUsed     uint64
	memBuffers  uint64
	memCached   uint64
	memFree     uint64
	memPercent  float64
	swapTotal   uint64
	swapUsed    uint64
	swapPercent float64
}

// readLocalMemInfo reads memory and swap from /proc/meminfo.
func readLocalMemInfo() memInfoResult {
	var r memInfoResult
	f, err := os.Open(procRoot + "/meminfo") // #nosec G304 -- procfs path from the operator-set HOST_PROC env var, validated at startup
	if err != nil {
		return r
	}
	defer f.Close()

	var memTotal, memAvail, memFree, buffers, cached, swapTotal, swapFree uint64
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 2 {
			continue
		}
		key := strings.TrimSuffix(fields[0], ":")
		val, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			continue
		}
		switch key {
		case "MemTotal":
			memTotal = val * 1024
		case "MemAvailable":
			memAvail = val * 1024
		case "MemFree":
			memFree = val * 1024
		case "Buffers":
			buffers = val * 1024
		case "Cached":
			cached = val * 1024
		case "SwapTotal":
			swapTotal = val * 1024
		case "SwapFree":
			swapFree = val * 1024
		}
	}

	r.memTotal = memTotal
	r.memFree = memFree
	r.memBuffers = buffers
	r.memCached = cached
	if memTotal > 0 && memAvail <= memTotal {
		r.memUsed = memTotal - memAvail
		r.memPercent = float64(r.memUsed) / float64(memTotal) * 100
	}
	r.swapTotal = swapTotal
	if swapTotal > 0 && swapFree <= swapTotal {
		r.swapUsed = swapTotal - swapFree
		r.swapPercent = float64(r.swapUsed) / float64(swapTotal) * 100
	}
	return r
}

// readLocalLoadAvg reads 1/5/15 minute load averages from /proc/loadavg.
func readLocalLoadAvg() (load1, load5, load15 float64) {
	data, err := os.ReadFile(procRoot + "/loadavg") // #nosec G304 -- procfs path from the operator-set HOST_PROC env var, validated at startup
	if err != nil {
		return 0, 0, 0
	}
	fields := strings.Fields(strings.TrimSpace(string(data)))
	if len(fields) >= 1 {
		load1, _ = strconv.ParseFloat(fields[0], 64)
	}
	if len(fields) >= 2 {
		load5, _ = strconv.ParseFloat(fields[1], 64)
	}
	if len(fields) >= 3 {
		load15, _ = strconv.ParseFloat(fields[2], 64)
	}
	return
}

// readSystemUptime reads system uptime from /proc/uptime in seconds.
func readSystemUptime() float64 {
	data, err := os.ReadFile(procRoot + "/uptime") // #nosec G304 -- procfs path from the operator-set HOST_PROC env var, validated at startup
	if err != nil {
		return 0
	}
	fields := strings.Fields(strings.TrimSpace(string(data)))
	if len(fields) < 1 {
		return 0
	}
	v, _ := strconv.ParseFloat(fields[0], 64)
	return v
}

// syscallStatfs is an alias for syscall.Statfs_t.
type syscallStatfs = syscall.Statfs_t

// statfs calls syscall.Statfs.
func statfs(path string, stat *syscallStatfs) error {
	return syscall.Statfs(path, stat)
}

// readLocalDisks reads disk usage for real filesystems via /proc/mounts + Statfs.
// diskRoot is the prefix under which the host's real mounts are reachable for
// statfs. In a container, bind-mount the host root (rslave) at /host/root and
// set HOST_ROOT=/host/root so every host filesystem (/, /var, /boot, ...) is
// measurable; empty (native) statfs's the mount paths directly.
var diskRoot = os.Getenv("HOST_ROOT")

func diskStatfsPath(mount string) string {
	if diskRoot == "" {
		return mount
	}
	return strings.TrimRight(diskRoot, "/") + mount
}

func readLocalDisks() []DiskInfo {
	f, err := os.Open(procRoot + "/mounts") // #nosec G304 -- procfs path from the operator-set HOST_PROC env var, validated at startup
	if err != nil {
		return nil
	}
	defer f.Close()

	seen := make(map[string]bool)
	var disks []DiskInfo
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 2 {
			continue
		}
		device := fields[0]
		mount := fields[1]
		fstype := ""
		if len(fields) >= 3 {
			fstype = fields[2]
		}
		// Skip virtual filesystems
		if fstype == "tmpfs" || fstype == "devtmpfs" || fstype == "sysfs" ||
			fstype == "proc" || fstype == "cgroup" || fstype == "cgroup2" ||
			fstype == "overlay" || fstype == "devpts" || fstype == "securityfs" ||
			fstype == "debugfs" || fstype == "tracefs" || fstype == "hugetlbfs" ||
			fstype == "mqueue" || fstype == "pstore" || fstype == "configfs" ||
			fstype == "fusectl" || fstype == "binfmt_misc" || fstype == "autofs" ||
			fstype == "efivarfs" || fstype == "bpf" || fstype == "nsfs" ||
			fstype == "fuse.portal" || fstype == "fuse.gvfsd-fuse" || fstype == "ramfs" {
			continue
		}
		if !strings.HasPrefix(device, "/dev/") {
			continue
		}
		// Skip snap/loop mounts
		if strings.HasPrefix(device, "/dev/loop") {
			continue
		}
		if seen[device] {
			continue
		}
		seen[device] = true

		// Resolve to a path this process can statfs (host-root prefix inside a
		// container). Skip single-file bind mounts (mount point is a file, not a
		// drive — e.g. docker's /etc/resolv.conf).
		abs := diskStatfsPath(mount)
		if fi, err := os.Stat(abs); err != nil || !fi.IsDir() {
			continue
		}

		var stat syscallStatfs
		if err := statfs(abs, &stat); err != nil {
			continue
		}
		total := stat.Blocks * uint64(stat.Bsize)         // #nosec G115 -- statfs block size, positive
		free := stat.Bavail * uint64(stat.Bsize)          // #nosec G115 -- statfs block size, positive
		used := total - (stat.Bfree * uint64(stat.Bsize)) // #nosec G115 -- statfs block size, positive
		var pct float64
		if total > 0 {
			pct = float64(used) / float64(total) * 100
		}
		disks = append(disks, DiskInfo{
			Mount:      mount,
			Filesystem: device,
			SizeBytes:  total,
			UsedBytes:  used,
			AvailBytes: free,
			UsePercent: pct,
		})
	}
	// If nothing surfaced (e.g. container root is overlay and no host mounts are
	// visible), report the reachable root filesystem as "/".
	if len(disks) == 0 {
		root := "/"
		if diskRoot != "" {
			root = diskRoot
		}
		var stat syscallStatfs
		if err := statfs(root, &stat); err == nil && stat.Blocks > 0 {
			total := stat.Blocks * uint64(stat.Bsize)         // #nosec G115 -- statfs block size, positive
			free := stat.Bavail * uint64(stat.Bsize)          // #nosec G115 -- statfs block size, positive
			used := total - (stat.Bfree * uint64(stat.Bsize)) // #nosec G115 -- statfs block size, positive
			var pct float64
			if total > 0 {
				pct = float64(used) / float64(total) * 100
			}
			disks = append(disks, DiskInfo{
				Mount: "/", Filesystem: "root",
				SizeBytes: total, UsedBytes: used, AvailBytes: free, UsePercent: pct,
			})
		}
	}
	return disks
}

// readLocalNetConnections counts TCP connection states from /proc/net/tcp and /proc/net/tcp6.
func readLocalNetConnections() NetConnections {
	var nc NetConnections
	for _, path := range []string{procRoot + "/net/tcp", procRoot + "/net/tcp6"} {
		f, err := os.Open(path) // #nosec G304 -- procfs path from the operator-set HOST_PROC env var, validated at startup
		if err != nil {
			continue
		}
		scanner := bufio.NewScanner(f)
		scanner.Scan() // skip header
		for scanner.Scan() {
			fields := strings.Fields(scanner.Text())
			if len(fields) < 4 {
				continue
			}
			// Field 3 is connection state in hex
			switch fields[3] {
			case "01": // ESTABLISHED
				nc.Established++
			case "06": // TIME_WAIT
				nc.TimeWait++
			case "08": // CLOSE_WAIT
				nc.CloseWait++
			}
		}
		f.Close() // #nosec G104 -- close on a read/cleanup path; nothing was buffered that a close error could lose
	}
	return nc
}

// readLocalProcessCounts counts total processes and zombies from /proc.
func readLocalProcessCounts() (total, zombie int) {
	entries, err := os.ReadDir(procRoot)
	if err != nil {
		return 0, 0
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		// Only numeric directories are PIDs
		if len(e.Name()) == 0 || e.Name()[0] < '0' || e.Name()[0] > '9' {
			continue
		}
		total++
		// Check status for zombie
		statPath := procRoot + "/" + e.Name() + "/stat"
		data, err := os.ReadFile(statPath) // #nosec G304 -- procfs path from the operator-set HOST_PROC env var, validated at startup
		if err != nil {
			continue
		}
		// Format: pid (comm) state ...
		// Find the closing paren to get state
		s := string(data)
		idx := strings.LastIndexByte(s, ')')
		if idx == -1 || idx+2 >= len(s) {
			continue
		}
		state := strings.TrimSpace(s[idx+1 : idx+3])
		if state == "Z" {
			zombie++
		}
	}
	return
}

// fetchClient answers for the configured address, as the scrape and health
// clients do: a redirect is a failed fetch. Callers bound it with a context.
var fetchClient = &http.Client{
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// fetchURL fetches the body of a URL with the given context.
func fetchURL(ctx context.Context, url string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return "", err
	}
	resp, err := fetchClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GET %s: status %d", url, resp.StatusCode)
	}
	// A host summary is a few KB; the cap keeps a misbehaving peer from
	// streaming unbounded data into the dashboard.
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	return string(body), nil
}

// wellConn is The Well as the dashboard uses it: the pool and the bridge
// that writes Akira's health reports through it.
type wellConn struct {
	db     *sql.DB
	bridge *database.WotanBridge
}

func (s *Server) setWell(db *sql.DB) {
	s.well.Store(&wellConn{db: db, bridge: database.NewWotanBridge(db)})
}

// stopping: the server is shutting down, or ctx has ended.
func (s *Server) stopping(ctx context.Context) bool {
	select {
	case <-s.shutdown:
		return true
	default:
		return ctx.Err() != nil
	}
}

// persistsHealth: there is a Wotan client to read the health reports from.
func (s *Server) persistsHealth() bool {
	return s.config.WotanAddr != "" && s.config.WotanClient != nil
}

// connectWell opens The Well as the dashboard's writer; a test puts another
// in its place before NewServer.
var connectWell = func(ctx context.Context) (*sql.DB, error) {
	return database.Connect(ctx, database.OpsWriterConfig())
}

// startWell is Start's part for The Well: stream the health reports into
// it, or first wait for it when it did not answer as the server was built.
func (s *Server) startWell(ctx context.Context) {
	switch {
	case s.wellRetry:
		go s.connectWellLater(ctx, wellRetryFirst, wellRetryMax)
	case s.well.Load() != nil && s.persistsHealth():
		go s.persistHealthReports(ctx)
	}
}

// How long connectWellLater waits between tries: doubling from the first
// to the cap. Every wellRetrySay-th failure is logged again, so a wrong
// password or TLS setting, which no wait repairs, stays visible.
const (
	wellRetryMax = time.Minute
	wellRetrySay = 10
)

var wellRetryFirst = 5 * time.Second // a variable for the test of Start's part

// connectWellLater is the retry for a Well that did not answer when the
// server was built. It tries until one connection works or ctx ends, logs
// the recovery only (the first failure is already logged), and then does
// what Start does with a Well connected from the beginning.
func (s *Server) connectWellLater(ctx context.Context, first, max time.Duration) {
	wait, failures := first, 1 // the one at start
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.shutdown:
			return
		case <-time.After(wait):
		}
		db, err := s.wellConnect(ctx)
		if err != nil {
			failures++
			if failures%wellRetrySay == 0 {
				s.log.Warn().Err(err).Int("failed_attempts", failures).Msg("Postgres still unavailable — health persistence still waits for it")
			}
			if wait *= 2; wait > max {
				wait = max
			}
			continue
		}
		if s.stopping(ctx) { // stopped while connecting: nobody would close it
			_ = db.Close()
			return
		}
		s.setWell(db)
		if s.stopping(ctx) { // Shutdown may have looked just before the store
			if well := s.well.Swap(nil); well != nil {
				_ = well.db.Close()
			}
			return
		}
		s.log.Info().Int("failed_attempts", failures).Msg("Postgres connected — health persistence enabled (The Well)")
		if s.persistsHealth() {
			s.persistHealthReports(ctx)
		}
		return
	}
}

// persistHealthReports streams system.health.reports into The Well until
// ctx ends, reconnecting after any failure. A report the gate or the bridge
// refuses is counted and skipped; the bridge ignores anything older than what
// it holds, so a reconnect that replays messages cannot move the state
// backwards.
func (s *Server) persistHealthReports(ctx context.Context) {
	const retry = 10 * time.Second
	gate := newHealthReportGate(s.metricsRegistry, s.log)
	for ctx.Err() == nil {
		c := s.config.WotanClient // the process's client (ADR-147 Phase 7)
		_, err := c.Subscribe(ctx, database.HealthReportTopic, "dashboard-backend")
		var ch <-chan *wotanClient.Message
		if err == nil {
			ch, err = c.StreamMessages(ctx, database.HealthReportTopic)
		}
		if err != nil {
			s.log.Warn().Err(err).Msg("health persistence: cannot stream health reports; retrying")
		} else {
			s.log.Info().Str("topic", database.HealthReportTopic).Msg("health persistence: streaming into The Well")
			well := s.well.Load()
			if well == nil { // Shutdown took it
				return
			}
			gate.consume(ctx, ch, well.bridge.HandleHealthReport)
		}
		select {
		case <-ctx.Done():
		case <-time.After(retry):
		}
	}
}

// moduleSyncInterval is how often module health targets are re-read.
const moduleSyncInterval = 30 * time.Second

// syncModuleTargets registers and removes module health targets from the
// fragments under /run/unheaded/modules, at start and every interval until
// ctx ends, and publishes the per-module target counts.
func (s *Server) syncModuleTargets(ctx context.Context, interval time.Duration) {
	seen := map[string]bool{"": true}
	step := func() {
		added, removed := s.healthMonitor.SyncModuleServices(health.ModuleEndpoints(s.log))
		if added+removed > 0 {
			s.log.Info().Int("added", added).Int("removed", removed).Msg("module health targets changed")
		}
		counts := s.healthMonitor.TargetCounts()
		for mod := range seen {
			if _, ok := counts[mod]; !ok {
				s.healthTargets.WithLabelValues(mod).Set(0)
			}
		}
		for mod, n := range counts {
			seen[mod] = true
			s.healthTargets.WithLabelValues(mod).Set(float64(n))
		}
	}
	step()
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			step()
		}
	}
}
