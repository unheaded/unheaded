// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

// Package main - THE ORACLE'S ANTRE
// The Timeguru Service: Living timeline API for the Unheaded Kingdom
package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	"unheaded/pkg/auth"
	"unheaded/pkg/cmdline"
	"unheaded/pkg/critalert"
	"unheaded/pkg/database"
	"unheaded/pkg/discovery"
	"unheaded/pkg/healthreport"
	"unheaded/pkg/httputil"
	"unheaded/pkg/logagg"
	"unheaded/pkg/logger"
	"unheaded/pkg/metrics"
	"unheaded/pkg/ports"
	utls "unheaded/pkg/tls"
	"unheaded/pkg/transport"
	wotanClient "unheaded/pkg/wotan-client"
	"unheaded/services/timeguru/internal/api"
	"unheaded/services/timeguru/internal/parser"
	"unheaded/services/timeguru/internal/storage"
	tsync "unheaded/services/timeguru/internal/sync"
)

const (
	defaultPort         = "19000"
	defaultWotanAddr    = "localhost:18000" // HTTP control plane
	defaultTimelinePath = "./references/timeline.md"
	shutdownTimeout     = 30 * time.Second
	wotanTopic          = "timeline.updates"
	wotanDisplayName    = "timeguru" // must match configs/wotan.yaml topics.auto_approve; "timeguru-service" sat pending forever
)

// fileWatchInterval is how often timeline.md is looked at.
var fileWatchInterval = 5 * time.Second

// traceIDCounter avoids collision risk of UnixNano()-only IDs under high throughput
var traceIDCounter int64

// Config holds service configuration
type Config struct {
	Listen        []string // TIMEGURU_LISTEN; default every interface on PORT
	WotanAddr     string   // HTTP control plane (subscribe, publish)
	WotanGRPCAddr string   // gRPC data plane (streaming) — preferred for perf
	TimelinePath  string
	SyncDir       string // directory for synced timeline files (JSON/YAML/MD)
}

func main() {
	cmdline.Parse(cmdline.Spec{Name: "timeguru", Purpose: "Timeguru: the Kingdom's timeline service. Configured from the environment; takes no options."})
	wotanClient.InitServiceIdentity("timeguru") // ADR-103 §6: every Wotan call carries timeguru's service token
	// Configure zerolog — structured JSON in prod, console for dev
	logger.MustStart("timeguru")
	log.Logger = zerolog.New(zerolog.ConsoleWriter{Out: os.Stderr, TimeFormat: time.RFC3339}).
		With().Timestamp().Str("service", "timeguru").Logger()

	log.Info().Msg("THE ORACLE'S ANTRE AWAKENS — Timeguru Service v1.0.0")

	// Load config from environment with defensive defaults
	config, err := loadConfig()
	if err != nil {
		log.Fatal().Err(err).Msg("settings: refusing to start")
	}

	log.Info().
		Strs("listen", config.Listen).
		Str("wotan_http", config.WotanAddr).
		Str("wotan_grpc", config.WotanGRPCAddr).
		Str("timeline_path", config.TimelinePath).
		Str("sync_dir", config.SyncDir).
		Msg("configuration loaded")

	// The timeline lives in memory, built from the file, with the Well's
	// timeline_milestones as its one home (ADR-147, migration 050). The Well
	// is connected in the background below; until then timeguru serves the
	// file read-only.
	store := storage.New()
	defer store.Close()

	// Try to load timeline from markdown file on startup. The watcher comes
	// first, so a change made while the rest starts is seen; nil with no file.
	timelineLoaded := false
	var watcher *parser.FileWatcher
	if config.TimelinePath != "" {
		watcher, _ = parser.NewFileWatcher(config.TimelinePath)
		if err := loadTimelineFromFile(context.Background(), config.TimelinePath, store); err != nil {
			log.Warn().Err(err).Str("path", config.TimelinePath).Msg("could not load timeline.md, starting with empty timeline")
		} else {
			log.Info().Msg("timeline loaded from markdown file")
			timelineLoaded = true
		}
	}

	// Initialize transport config and health server
	transportCfg := transport.DefaultConfig()
	transport.ConfigFromEnv(&transportCfg)
	if config.WotanAddr != "" {
		transportCfg.WotanHTTPAddr = config.WotanAddr
	}
	if config.WotanGRPCAddr != "" {
		transportCfg.WotanGRPCAddr = config.WotanGRPCAddr
	}
	healthSrv := transport.NewHealthServer("timeguru")

	// The process's one Wotan client (ADR-147 Phase 7): discovery, health
	// reports, log forwarding and the subscriptions below all use it.
	// Creating it does not need Wotan up; the subscriptions keep retrying
	// in the background.
	wotan, err := initWotan(transportCfg)
	if err != nil {
		log.Warn().Err(err).Msg("Wotan client could not be created (bad address?), continuing without Wotan integration")
		wotan = nil
		healthSrv.SetGRPCStatus(false)
	} else {
		defer wotan.Close()
	}

	// Log aggregation publisher — forwards structured logs to Wotan
	var logConn transport.Connection
	if wotan != nil {
		var err error
		if logConn, err = logagg.Connect(context.Background(), wotan, transportCfg.WotanHTTPAddr, "timeguru"); err != nil {
			// best-effort: logs stay local, but say why so a nil here is not silent
			log.Warn().Err(err).Msg("log aggregation: no transport connection; logs not forwarded")
			logConn = nil
		}
	}
	logPublisher := logagg.NewPublisher("timeguru", logConn)
	log.Logger = log.Logger.Hook(logPublisher)

	// Initialize HTTP handler
	handler := api.NewHandler(store)
	handler.SetWellHealth(func() any { return store.WellState() })
	// crit is set once the subscriptions start (below), after serving
	// begins, so /health reads it through an atomic pointer.
	var crit atomic.Pointer[critalert.Tracker]
	if wotan != nil {
		handler.SetWotanHealth(func() any { return wotan.Health() })
		handler.SetCriticalAlerts(func() any {
			if t := crit.Load(); t != nil {
				return t.Health()
			}
			return nil
		})
	}

	// Initialize file syncer if sync directory is configured
	if config.SyncDir != "" {
		syncer, err := tsync.NewSyncer(config.SyncDir)
		if err != nil {
			log.Warn().Err(err).Msg("sync setup failed")
		} else {
			handler.SetSyncer(syncer)
			log.Info().Str("dir", config.SyncDir).Msg("file sync enabled (JSON/YAML/MD)")

			// Initial sync from current timeline state
			if tl, err := store.GetTimeline(context.Background()); err == nil {
				result := syncer.Sync(tl)
				tsync.LogSyncResult(result)
			}
		}
	}

	// Setup HTTP router with all endpoints
	mux := http.NewServeMux()

	// Health & metrics — transport readiness endpoint
	// Ready = transport up and a timeline to serve. This handler used to
	// check transport only, so a timeguru with no timeline.md answered
	// ready while every /timeline request failed (east, 2026-10-23).
	mux.HandleFunc("/ready", httputil.ProbeMethods(func(w http.ResponseWriter, r *http.Request) {
		if healthSrv.Status() == transport.StatusDown {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"ready":false}`))
			return
		}
		handler.HandleReady(w, r)
	}))
	mux.HandleFunc("/health", httputil.ProbeMethods(handler.HandleHealth))

	// /metrics did not exist on this service at all — it answered 404, while
	// CLAUDE.md requires every component to publish metrics. Minimal
	// exposition for now: log-forwarding health, so a service shedding logs
	// is visible. Service-specific counters can join its registry.
	metricsHandler, err := newMetricsHandler(logPublisher)
	if err != nil {
		log.Fatal().Err(err).Msg("metrics registry")
	}
	mux.HandleFunc("/metrics", metricsHandler)

	registerAPIRoutes(mux, handler)

	// Auth (AUTH_ENABLED=true, ADR-103). A configuration auth cannot use
	// stops the service here rather than serving it open.
	srvHandler, err := wrapAuth(mux, auth.LoadServiceAuthConfig("timeguru"))
	if err != nil {
		log.Fatal().Err(err).Msg("auth: refusing to start (see ADR-103)")
	}
	srvHandler = httputil.SecurityHeaders(httputil.NewServiceMetrics("timeguru").Instrument(mux, srvHandler))

	// HTTP server with defensive timeouts
	srv := &http.Server{
		ReadHeaderTimeout: 10 * time.Second,
		Addr:              config.Listen[0],
		Handler:           srvHandler,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 20, // 1 MB
	}

	srv.RegisterOnShutdown(handler.StopStreams) // else an open stream holds the shutdown for its whole timeout

	// Graceful shutdown setup
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Service discovery registration (best-effort, nil conn until transport.Connect)
	discovery.Start(ctx, wotan, "timeguru", ports.PortOf(srv.Addr, ports.Timeguru))
	healthreport.StartService(ctx, wotan, "timeguru", healthreport.HealthURL(srv.Addr, ports.PortOf(srv.Addr, ports.Timeguru))) // ADR-029: a vote on Akira's ballot

	// TLS from UNHEADED_TLS_* (S-IRON-GATE Phase 8): misconfigured TLS is a
	// startup failure, never a plaintext listener.
	tlsOn, err := utls.ConfigureServer(srv)
	if err != nil {
		log.Fatal().Err(err).Msg("TLS: refusing to start")
	}

	// Start the HTTP server on every address or none. Bind synchronously so
	// that anything announced below can be fetched the moment the
	// announcement lands.
	lns, err := httputil.ListenAll(config.Listen)
	if err != nil {
		log.Fatal().Err(err).Msg("HTTP listen failed")
	}
	log.Info().Strs("listen", config.Listen).Bool("tls", tlsOn).Msg("HTTP server listening")
	log.Info().Msg("endpoints: /health, /timeline, /milestones, /api/v1/timeline/{sync,import,tasks,stream}")
	for _, ln := range lns {
		go func() {
			if err := utls.Serve(srv, ln); err != nil && err != http.ErrServerClosed {
				log.Fatal().Err(err).Msg("HTTP server failed")
			}
		}()
	}

	// Announce the timeline loaded at startup. The file watcher publishes on
	// change, but a restarted timeguru with new content would otherwise stay
	// silent until the next edit — and kanban only fetches on notification.
	// This sits AFTER the listener is bound: the first cut announced right
	// after the Wotan connect, kanban refetched immediately, and hit
	// connection refused because /timeline was not serving yet.
	// Wotan subscriptions (alerts.critical through pkg/critalert, timeline.updates) join in the
	// background and retry until Wotan answers; the startup announcement
	// goes out once the timeline topic is joined.
	if wotan != nil {
		var onJoined func()
		if timelineLoaded {
			onJoined = func() { publishTimelineUpdate(wotan, "timeline_loaded") }
		}
		crit.Store(startWotanSubscriptions(ctx, wotan, onJoined))
	}

	// The Well: retried every 1 s, doubling to 30 s, until it answers with
	// migration 050 applied; a Well without it is fatal, as kanban's is.
	go func() {
		store.Connect(ctx, connectWell, time.Second, 30*time.Second)
		if ctx.Err() == nil {
			// What the API changed before the restart is back only now.
			handler.AutoSync()
			if wotan != nil && wotan.IsApproved(wotanTopic) { // else the join announces it
				publishTimelineUpdate(wotan, "timeline_loaded")
			}
		}
	}()

	// Start file watcher for timeline.md auto-reload + sync
	if config.TimelinePath != "" {
		go watchTimelineFile(ctx, config.TimelinePath, watcher, store, wotan, handler)
	}

	// Wait for shutdown signal
	<-ctx.Done()
	log.Info().Msg("shutdown signal received")

	// Graceful shutdown with timeout
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()

	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Error().Err(err).Msg("HTTP server shutdown error")
	}

	log.Info().Msg("The Seer's Antre sleeps")
}

// newMetricsHandler serves a registry holding lp's counters together with
// the default registry (go_*, process_* and what linked libraries register
// at load, e.g. pkg/wotan-client). GET only.
func newMetricsHandler(lp *logagg.Publisher) (http.HandlerFunc, error) {
	reg := metrics.NewRegistry()
	if err := lp.RegisterCollectors(reg); err != nil {
		return nil, err
	}
	serve := metrics.HandlerFor(reg, metrics.DefaultRegistry)
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		serve.ServeHTTP(w, r)
	}, nil
}

// loadConfig loads configuration from environment variables with defensive defaults
func loadConfig() (Config, error) {
	listen, err := httputil.ListenSetting("TIMEGURU_LISTEN", getEnv("PORT", defaultPort))
	if err != nil {
		return Config{}, err
	}
	config := Config{
		Listen:        listen,
		WotanAddr:     getEnv("WOTAN_ADDR", defaultWotanAddr),
		WotanGRPCAddr: getEnv("WOTAN_GRPC_ADDR", "localhost:18001"),
		TimelinePath:  getEnv("TIMELINE_PATH", defaultTimelinePath),
		SyncDir:       os.Getenv("SYNC_DIR"), // empty: the directory of TimelinePath
	}

	// Defensive: validate all paths
	if config.WotanAddr == "" {
		config.WotanAddr = defaultWotanAddr
	}

	// Default sync dir to the directory containing timeline.md
	if config.SyncDir == "" && config.TimelinePath != "" {
		config.SyncDir = filepath.Dir(config.TimelinePath)
	}

	return config, nil
}

// getEnv retrieves environment variable with fallback
func getEnv(key, defaultValue string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return defaultValue
}

// connectWell opens timeguru's connection to the Well as app_timeguru. A
// Well without migration 050 stops the process: retrying cannot fix it.
func connectWell(ctx context.Context) (storage.Backend, error) {
	db, err := database.Connect(ctx, database.AppTimeguruConfig())
	if err != nil {
		log.Warn().Err(err).Msg("the Well is not answering; serving timeline.md read-only, retrying")
		return nil, err
	}
	// Two connections: a reload or an API update at a time. The Connect
	// default (10) would take the Well's budget to 54 of 47
	// (docs/architecture/THE_WELL_OPERATIONS.md, Connection Budget).
	db.SetMaxOpenConns(2)
	db.SetMaxIdleConns(1)
	if err := database.RequireMigrations(ctx, db, database.TimelineMigration); err != nil {
		_ = db.Close()
		var missing *database.ErrMigrationMissing
		if errors.As(err, &missing) {
			log.Fatal().Err(err).Msg("the Well lacks timeguru's migration (db/migrations/050)")
		}
		log.Warn().Err(err).Msg("the Well's ledger could not be read; serving timeline.md read-only, retrying")
		return nil, err
	}
	log.Info().Msg("connected to the Well (timeline_milestones)")
	return wellBackend{TimelineStore: database.NewTimelineStore(db), db: db}, nil
}

// wellBackend is the store with its pool: storage.Store.Connect closes a
// pool that fails to attach, and Close closes the one that did.
type wellBackend struct {
	*database.TimelineStore
	db interface{ Close() error }
}

func (w wellBackend) Close() error { return w.db.Close() }

// errNotLoaded wraps why a file is not the timeline served.
var errNotLoaded = errors.New("timeline file not loaded")

// loadTimelineFromFile parses timeline.md and stores it. An error that is not
// errNotLoaded is the Well's: the file is served.
func loadTimelineFromFile(ctx context.Context, filePath string, store *storage.Store) error {
	modTime := fileModTime(filePath)
	p, err := parser.NewMarkdownParser(filePath)
	if err != nil {
		return fmt.Errorf("%w: %w", errNotLoaded, err)
	}

	tl, err := p.Parse()
	if err != nil {
		return fmt.Errorf("%w: parse timeline: %w", errNotLoaded, err)
	}

	if err := store.Load(ctx, tl, modTime); err != nil {
		if errors.Is(err, storage.ErrRefused) {
			return fmt.Errorf("%w: %w", errNotLoaded, err)
		}
		return fmt.Errorf("load timeline: %w", err)
	}

	log.Info().
		Int("phases", len(tl.Phases)).
		Int("milestones", len(tl.Milestones)).
		Str("file", filePath).
		Msg("loaded timeline from file")

	return nil
}

// fileModTime is the file's modification time, or now when it cannot be
// read (then the file wins over every row).
func fileModTime(path string) time.Time {
	fi, err := os.Stat(path)
	if err != nil {
		return time.Now()
	}
	return fi.ModTime()
}

// watchTimelineFile watches for changes to timeline.md and reloads + syncs.
// watcher is nil when there was no file yet.
func watchTimelineFile(ctx context.Context, filePath string, watcher *parser.FileWatcher, store *storage.Store, wotan *wotanClient.Client, handler *api.Handler) {
	log.Info().Str("file", filePath).Dur("interval", fileWatchInterval).Msg("watching for changes")

	ticker := time.NewTicker(fileWatchInterval)
	defer ticker.Stop()

	var err error
	for {
		select {
		case <-ctx.Done():
			log.Info().Msg("file watcher stopped")
			return
		case <-ticker.C:
			var changed bool
			if watcher == nil {
				// No file at the start: it is read once it is there.
				if watcher, err = parser.NewFileWatcher(filePath); err != nil {
					continue
				}
				changed = true
			} else if changed, err = watcher.HasChanged(); err != nil {
				log.Error().Err(err).Msg("file watch error")
				continue
			}

			if changed {
				log.Info().Msg("timeline file changed, reloading")
				if !reloadTimeline(ctx, filePath, store) {
					continue
				}

				// Auto-sync to all format mirrors (JSON/YAML/MD)
				handler.AutoSync()

				// Publish update event to Wotan if connected
				if wotan != nil {
					go publishTimelineUpdate(wotan, "timeline_reloaded") // #nosec G118 -- fire-and-forget Wotan publish from a long-lived file watcher; not request-scoped
				}
			}
		}
	}
}

// reloadTimeline takes the changed file and reports whether it is served now.
// A file that is refused changes nothing, so nothing is announced.
func reloadTimeline(ctx context.Context, filePath string, store *storage.Store) bool {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	err := loadTimelineFromFile(ctx, filePath, store)
	switch {
	case errors.Is(err, errNotLoaded):
		log.Error().Err(err).Msg("timeline file not taken; serving the one before it")
		return false
	case err != nil:
		// The file is served either way; the Well catches up on the next
		// change.
		log.Error().Err(err).Msg("the Well did not take the reloaded timeline")
	}
	return true
}

// registerAPIRoutes registers the timeline and milestone routes.
func registerAPIRoutes(mux *http.ServeMux, handler *api.Handler) {
	// Timeline endpoints (multiple formats: JSON, YAML, Markdown)
	mux.HandleFunc("/timeline", handler.HandleGetTimelineWithFormat)
	mux.HandleFunc("/api/v1/timeline", handler.HandleGetTimelineWithFormat)

	// Sync & import endpoints
	mux.HandleFunc("/api/v1/timeline/sync", handler.HandleSync)
	mux.HandleFunc("/api/v1/timeline/import", handler.HandleImport)

	// Kanban tasks endpoint - transforms timeline data for kanban frontend
	mux.HandleFunc("/api/v1/timeline/tasks", handler.HandleGetTasks)

	// SSE stream endpoint - real-time timeline updates
	mux.HandleFunc("/api/v1/timeline/stream", handler.HandleTimelineStream)

	// Milestones endpoints
	mux.HandleFunc("/milestones", handler.HandleGetMilestones)
	mux.HandleFunc("/api/v1/milestones", handler.HandleGetMilestones)
	mux.HandleFunc("/milestones/", handleMilestoneRoutes(handler))
	mux.HandleFunc("/api/v1/milestones/", handleMilestoneRoutes(handler))
}

// wrapAuth puts auth in front of the mux (S-IRON-GATE Phase 6): with
// AUTH_ENABLED=true every route but /health, /ready and /metrics needs a
// token from an AUTH_ALLOW_CALLERS caller (kanban-app, which reads the
// timeline and may write it), and a write needs a write role.
func wrapAuth(h http.Handler, cfg auth.ServiceAuthConfig) (http.Handler, error) {
	return auth.NewServiceHandler(h, cfg, auth.ServiceRoutes{})
}

// handleMilestoneRoutes creates a handler for /milestones/:id routes
func handleMilestoneRoutes(handler *api.Handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Parse URL path segments — never use filepath on URL paths (traversal risk)
		// Expected: /milestones/{id}/update
		// Registered under /milestones/ and /api/v1/milestones/; trimming only
		// the first left the /api/v1 path untouched, so it always got 400.
		path := strings.TrimPrefix(r.URL.Path, "/api/v1")
		trimmed := strings.TrimPrefix(path, "/milestones/")
		if trimmed == "" || trimmed == path {
			http.Error(w, "milestone ID required", http.StatusBadRequest)
			return
		}

		parts := strings.SplitN(trimmed, "/", 2)
		milestoneID := parts[0]
		if milestoneID == "" {
			http.Error(w, "milestone ID required", http.StatusBadRequest)
			return
		}

		// /milestones/{id}/update
		if len(parts) == 2 && parts[1] == "update" {
			handler.HandleUpdateMilestone(w, r, milestoneID)
			return
		}

		http.NotFound(w, r)
	}
}

// initWotan creates the process's one Wotan client: HTTP for the control
// plane (subscribe/publish), gRPC for streams (transport.NewWotanClient;
// a missing gRPC address is an error). It does not talk to Wotan;
// startWotanSubscriptions joins the topics. It used to subscribe here once
// and, when Wotan was not up yet, timeguru ran without Wotan until it was
// restarted.
func initWotan(cfg transport.Config) (*wotanClient.Client, error) {
	client, err := transport.NewWotanClient(cfg)
	if err != nil {
		return nil, fmt.Errorf("create Wotan client: %w", err)
	}
	log.Info().Str("http", cfg.WotanHTTPAddr).Str("grpc", cfg.WotanGRPCAddr).Msg("Wotan client created")
	return client, nil
}

// startWotanSubscriptions attaches pkg/critalert (alerts.critical, as every
// service on the bus does) and joins the timeline topic in the background,
// streaming both, and keeps retrying
// (1 s doubling to 30 s) until ctx ends, so a Wotan that starts after
// timeguru, or restarts, is picked up without restarting timeguru. onJoined,
// if not nil, runs once the timeline topic is first joined.
func startWotanSubscriptions(ctx context.Context, client *wotanClient.Client, onJoined func()) *critalert.Tracker {
	crit := critalert.Attach(ctx, client, wotanDisplayName)
	go func() {
		_ = client.SubscribeWithRetry(ctx, wotanTopic, wotanDisplayName, handleTimelineMessage)
	}()
	if onJoined != nil {
		go func() {
			t := time.NewTicker(250 * time.Millisecond)
			defer t.Stop()
			for !client.IsApproved(wotanTopic) {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
				}
			}
			onJoined()
		}()
	}
	return crit
}

// publishTimelineUpdate publishes an update event to Wotan with trace_id
func publishTimelineUpdate(client *wotanClient.Client, eventType string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Generate trace_id using atomic counter + timestamp to avoid collisions
	counter := atomic.AddInt64(&traceIDCounter, 1)
	traceID := fmt.Sprintf("timeguru-%d-%d", time.Now().Unix(), counter)

	payload := fmt.Sprintf(`{"event":"%s","timestamp":"%s","timestamp_ms":%d,"source":"timeguru","service":"timeguru","trace_id":"%s"}`,
		eventType, time.Now().Format(time.RFC3339), time.Now().UnixMilli(), traceID)

	err := client.Publish(ctx, wotanTopic, []byte(payload))
	if err != nil {
		log.Error().Err(err).Str("event", eventType).Msg("failed to publish update event")
		return
	}

	log.Info().Str("event", eventType).Str("trace_id", traceID).Msg("published event")
}

// handleTimelineMessage logs a message on the timeline topic.
func handleTimelineMessage(msg *wotanClient.Message) {
	log.Info().
		Str("message_id", msg.MessageID).
		Int64("seq", msg.Seq).
		Str("topic", msg.Topic).
		Str("sender", msg.SenderID).
		Msg("received message (processing deferred)")
}
