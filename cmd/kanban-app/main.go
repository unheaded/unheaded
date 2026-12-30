// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

/*
 * This file is part of the Unheaded distributed system platform.
 *
 * Unheaded is licensed under the GNU General Public License v3.0 or later.
 * See the LICENSE file in the root directory for the full license text.
 *
 * For protocol specifications, see LICENSE-PROTOCOLS.
 * For GPL 2.0-licensed components (DOOM engine), see doom/LICENSE.
 */

// Package main provides the kanban-app server
// Serves the Kanban dashboard and proxies to TimeGuru API
package main

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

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
)

// Package-level logger instance
var log = logger.New(os.Stderr)

//go:embed all:static
var staticFiles embed.FS

// Config holds server configuration
type Config struct {
	Port            string
	Listen          []string // KANBAN_LISTEN; empty: every interface on Port
	TimeGuruAddr    string
	WotanAddr       string
	ReadTimeout     time.Duration
	WriteTimeout    time.Duration
	ShutdownTimeout time.Duration
	BasePath        string // KANBAN_BASE_PATH (basepath.go); "": the root
}

// Task represents a kanban task
type Task struct {
	ID          string     `json:"id"`
	GUID        string     `json:"guid,omitempty"` // Unique UUID for cross-referencing and linking
	Title       string     `json:"title"`
	Description string     `json:"description,omitempty"`
	Status      string     `json:"status"`
	Type        string     `json:"type,omitempty"`
	Owner       string     `json:"owner,omitempty"`
	Progress    int        `json:"progress,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
	DeletedAt   *time.Time `json:"deleted_at,omitempty"`  // Soft delete timestamp (nil = active)
	ArchivedAt  *time.Time `json:"archived_at,omitempty"` // Archive timestamp (nil = not archived)
	Commits     string     `json:"commits,omitempty"`     // JSONB array of linked git commits
}

// Server holds the HTTP server and dependencies
type Server struct {
	config     Config
	httpServer *http.Server
	store      TaskStore // the Well (through well), or a test's store
	well       *wellGate // the Well's gate; nil for a server given its own store
	copy       boardCopy // the standalone board's cards (boardcopy.go); the TaskManager has its own
	sync       *wellSync // renews the copy (wellsync.go); nil until watchWell
	// archiveNeedsLogin: auth is on, so deleted and archived cards are read
	// with a login only (archiveBehindLogin).
	archiveNeedsLogin bool
	streamLife        time.Duration // of /api/v1/stream; 0: defaultStreamLife

	tasks           []Task // DEPRECATED: Use store or taskManager instead
	tasksMu         sync.RWMutex
	sseClients      map[chan []byte]bool // false: it missed an event and must read the board again
	sseMu           sync.RWMutex
	taskManager     *TaskManager            // Wotan-integrated task management
	timelineManager *TimelineManager        // Standalone Timeguru HTTP polling fallback
	healthSrv       *transport.HealthServer // Unified transport health
	ctx             context.Context         // server lifecycle context
	cancel          context.CancelFunc      // cancels ctx on shutdown

	// registry produces the /metrics body; this service used to assemble that
	// text with fmt.Fprintf calls.
	registry *metrics.Registry

	// freshness is when the board last changed, as the Well says (freshness.go).
	freshness *boardFreshness

	// wellAsk is /ready's question to the Well (ready.go); nil for a server
	// given its own store, and for one whose handler was not built.
	wellAsk *httputil.ReadyAsk

	// logPublisher, when set, contributes log-forwarding counters.
	logPublisher *logagg.Publisher

	// minter, when set, mints kanban-app's service tokens for the calls it
	// makes (Timeguru's timeline, S-IRON-GATE Phase 6).
	minter *auth.ServiceTokenMinter
	// runbooks lists runbooks/ for the Runbooks view (runbooks.go); nil:
	// the runbook routes answer 503.
	runbooks *runbookCatalog

	// The Zhen module's runs (unheaded_zhen, ADR-149): a small pool opened on
	// the first card detail read while the module is on (zhenruns.go).
	runsMu   sync.Mutex
	runsDB   *sql.DB
	openRuns func(context.Context, database.Config) (*sql.DB, error)
}

// initMetrics registers every series this service publishes. Values are read
// at scrape time from the state the server already maintains.
func (s *Server) initMetrics() {
	s.registry = metrics.NewRegistry()

	s.registry.MustRegister(metrics.NewFuncGauge(
		"kanban_tasks_total", "Total tasks", nil, func() float64 {
			if s.taskManager != nil {
				return float64(len(s.taskManager.GetAllTasks()))
			}
			s.tasksMu.RLock()
			defer s.tasksMu.RUnlock()
			return float64(len(s.tasks))
		}))

	s.registry.MustRegister(metrics.NewFuncGauge(
		"kanban_sse_clients_active", "Active SSE client connections", nil, func() float64 {
			s.sseMu.RLock()
			defer s.sseMu.RUnlock()
			return float64(len(s.sseClients))
		}))

	s.registry.MustRegister(metrics.NewFuncGauge(
		"kanban_wotan_enabled", "Whether Wotan integration is enabled", nil, func() float64 {
			if s.taskManager != nil {
				return 1
			}
			return 0
		}))

	s.freshness = newBoardFreshness(func() TaskStore { return s.store })
	s.registry.MustRegister(metrics.NewOptionalGauge(
		"unheaded_kanban_board_last_change_timestamp_seconds",
		"Unix time of the newest change to any card, as the Well says; absent while the Well does not answer or the board is empty",
		nil, s.freshness.value))
}

// SetLogPublisher attaches a logagg publisher and registers its counters in
// the registry /metrics serves, replacing a previous publisher's. Optional:
// nil removes them.
func (s *Server) SetLogPublisher(p *logagg.Publisher) error {
	s.tasksMu.Lock()
	defer s.tasksMu.Unlock()
	if s.logPublisher != nil {
		s.logPublisher.UnregisterCollectors(s.registry)
		s.logPublisher = nil
	}
	if p == nil {
		return nil
	}
	if err := p.RegisterCollectors(s.registry); err != nil {
		return err
	}
	s.logPublisher = p
	return nil
}

// NewServer creates a new kanban server with standalone timeline polling.
// Its task store is the Well, through a gate that waits for it.
func NewServer(cfg Config) *Server {
	g := newWellGate()
	s := newServerOnGate(cfg, g)
	openWell(s.ctx, g)
	return s
}

// newServerOnGate is the standalone server on a Well gate the caller has
// opened (NewServer's own, or main's when the TaskManager does not start:
// one gate per process, REV-5).
func newServerOnGate(cfg Config, g *wellGate) *Server {
	ctx, cancel := context.WithCancel(context.Background())
	s := &Server{
		config:     cfg,
		sseClients: make(map[chan []byte]bool),
		ctx:        ctx,
		cancel:     cancel,
		runbooks:   newRunbookCatalogFromEnv(),
	}
	s.initMetrics()

	// The Well is the source of cards (a fresh Well gets the Genesis cards
	// from migration 034). Without it the board waits, read-only, and the
	// gate connects it when it answers (well_wait.go).
	s.well = g
	s.store = g

	// Create standalone TimelineManager for direct Timeguru HTTP polling
	s.timelineManager = NewTimelineManager(func(eventType string, data interface{}) {
		s.broadcastUpdate(eventType, data)
	})
	return s
}

// serverWithWotan builds the server on the Wotan client with gate as its
// task store. When the TaskManager does not start (Wotan late) it returns
// the standalone server and the error.
func serverWithWotan(cfg Config, busClient WotanClient, gate *wellGate, initTimeout time.Duration) (*Server, error) {
	// The streams start in Initialize, before there is a server; no page is
	// open then either.
	var started atomic.Pointer[Server]
	broadcast := func(eventType string, data interface{}) {
		if s := started.Load(); s != nil {
			s.broadcastUpdate(eventType, data)
		}
	}
	var kanbanStore TaskStore = gate
	taskManager, err := NewTaskManager(busClient, broadcast, kanbanStore)
	if err != nil {
		return newServerOnGate(cfg, gate), err
	}
	ctx, cancel := context.WithTimeout(context.Background(), initTimeout)
	defer cancel()
	if err := taskManager.Initialize(ctx); err != nil {
		taskManager.streamCancel() // not Close: that closes the process's one Wotan client
		return newServerOnGate(cfg, gate), err
	}
	server := NewServerWithTaskManager(cfg, taskManager, kanbanStore)
	server.well = gate
	started.Store(server)
	return server, nil
}

// NewServerWithTaskManager creates a server with Wotan integration and shared Store.
func NewServerWithTaskManager(cfg Config, tm *TaskManager, store TaskStore) *Server {
	ctx, cancel := context.WithCancel(context.Background())
	s := &Server{
		config:      cfg,
		store:       store,
		sseClients:  make(map[chan []byte]bool),
		taskManager: tm,
		ctx:         ctx,
		cancel:      cancel,
		runbooks:    newRunbookCatalogFromEnv(),
	}
	s.initMetrics()
	return s
}

// buildHandler is the mux behind the middleware stack, with auth from
// authCfg. With AUTH_ENABLED=true every read stays open (the board, its
// static UI, SSE: CLAUDE.md, The Meta Moment), and a write needs a token
// from an AUTH_ALLOW_CALLERS caller or an operator user token.
func (s *Server) buildHandler(authCfg auth.ServiceAuthConfig) (http.Handler, error) {
	if err := s.askWellForReady(); err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	// API routes - tasks at canonical /api/v1/tasks
	mux.HandleFunc("/api/v1/tasks", s.handleTasks)
	mux.HandleFunc("/api/v1/tasks/", s.handleTaskByID)      // For /tasks/:id
	mux.HandleFunc("/api/v1/timeline/tasks", s.handleTasks) // Legacy compatibility
	mux.HandleFunc("/api/v1/stream", s.handleSSE)
	mux.HandleFunc("/ws", s.handleWebSocket) // WebSocket endpoint
	mux.HandleFunc("/api/v1/health", s.handleHealth)
	mux.HandleFunc("/health", httputil.ProbeMethods(s.handleHealth))
	mux.HandleFunc("/ready", httputil.ProbeMethods(s.handleReady))
	mux.HandleFunc("/metrics", s.handleMetrics)

	// Timeline API endpoints - THE META MOMENT
	mux.HandleFunc("/api/v1/timeline", s.handleTimeline)
	mux.HandleFunc("/api/v1/timeline/cards", s.handleTimelineCards)

	// Runbooks view and cards from runbooks (runbooks.go)
	s.registerRunbookRoutes(mux)
	// Board login (pkg/bff): /auth/auth.js always, /auth/login|me|logout
	// with auth on and AUTH_ISSUER_URL set (auth_bff.go).
	authRoutes, err := s.kanbanAuthRoutes(mux, authCfg)
	if err != nil {
		return nil, err
	}

	// Static files - embedded in binary
	staticFS, err := fs.Sub(staticFiles, "static")
	if err != nil {
		return nil, fmt.Errorf("static files: %w", err)
	}
	index, err := indexHandler(staticFS, s.config.BasePath, httputil.Files(http.FS(staticFS)))
	if err != nil {
		return nil, err
	}
	mux.Handle("/", index)

	// Apply middleware stack (order matters!)
	var handler http.Handler = mux
	handler = requestSizeLimitMiddleware(1024 * 1024)(handler) // 1MB max request
	handler = securityHeadersMiddleware(handler)               // Security headers

	// Auth (AUTH_ENABLED=true, ADR-103): reads open, writes need an operator
	// session (board login) or a token.
	handler, err = s.archiveBehindLogin(handler, authCfg, authRoutes)
	if err != nil {
		return nil, err
	}

	handler = corsMiddleware(handler) // CORS

	// Rate limiting (configurable)
	if getEnv("RATE_LIMIT_ENABLED", "true") == "true" {
		rateLimiter := NewRateLimiter(s.ctx, 120, 30) // 120 req/min, burst 30 (page load is ~15 resources)
		handler = rateLimitMiddleware(rateLimiter, authCfg.Proxies)(handler)
		log.Info().Msg("Rate limiting enabled: 120 req/min, burst 30")
	}

	// Outside auth, CORS and the limiter, so that a refusal has a line; the
	// request ID outside that, so that the line has one.
	handler = requestIDMiddleware(accessLog(handler, authCfg.Proxies))

	// Outermost, so rate-limited and CORS-rejected requests are counted too.
	handler = httputil.SecurityHeaders(httputil.NewServiceMetrics("kanban").Instrument(mux, handler))
	return handler, nil
}

// Start starts the HTTP server. A configuration auth cannot use is an
// error here, so the service exits instead of serving writes open.
func (s *Server) Start() error {
	lns, err := s.listen()
	if err != nil {
		return err
	}
	return s.serve(lns)
}

// listen builds the server and opens every address it is to serve on, or
// none (pkg/httputil): never up on part of the list.
func (s *Server) listen() ([]net.Listener, error) {
	tlsOn, err := s.buildHTTPServer()
	if err != nil {
		return nil, err
	}
	addrs := s.config.listenAddrs()
	lns, err := httputil.ListenAll(addrs)
	if err != nil {
		return nil, err
	}

	log.Info().
		Str("listen", strings.Join(addrs, ",")).
		Bool("tls", tlsOn).
		Str("timeguru", s.config.TimeGuruAddr).
		Str("wotan", s.config.WotanAddr).
		Bool("wotan_enabled", s.taskManager != nil).
		Msg("Starting kanban-app server")

	return lns, nil
}

// serve answers on lns until one of them ends: Shutdown ends them all, and
// one that fails stops the program.
func (s *Server) serve(lns []net.Listener) error {
	errc := make(chan error, len(lns))
	for _, ln := range lns {
		go func() { errc <- utls.Serve(s.httpServer, ln) }()
	}
	return <-errc
}

// listenAddrs is where the board listens.
func (c Config) listenAddrs() []string {
	if len(c.Listen) > 0 {
		return c.Listen
	}
	return []string{":" + c.Port}
}

// buildHTTPServer sets s.httpServer from the configuration and the
// environment, TLS included, and says whether TLS is on.
func (s *Server) buildHTTPServer() (tlsOn bool, err error) {
	handler, err := s.buildHandler(auth.LoadServiceAuthConfig("kanban-app"))
	if err != nil {
		return false, fmt.Errorf("auth: %w (see ADR-103)", err)
	}

	s.httpServer = &http.Server{
		ReadHeaderTimeout: 10 * time.Second,
		Addr:              s.config.listenAddrs()[0],
		Handler:           handler,
		ReadTimeout:       s.config.ReadTimeout,
		WriteTimeout:      s.config.WriteTimeout,
		IdleTimeout:       5 * s.config.ReadTimeout,
		MaxHeaderBytes:    1 << 20, // 1 MB
	}
	// TLS from UNHEADED_TLS_* (S-IRON-GATE Phase 8): misconfigured TLS is an
	// error, never a plaintext listener.
	return utls.ConfigureFront(s.httpServer)
}

// Shutdown gracefully shuts down the server
func (s *Server) Shutdown(ctx context.Context) error {
	// Cancel server-scoped context (stops rate limiter cleanup, etc.)
	s.cancel()

	// Close all SSE connections
	s.sseMu.Lock()
	for ch := range s.sseClients {
		close(ch)
		delete(s.sseClients, ch)
	}
	s.sseMu.Unlock()

	return s.httpServer.Shutdown(ctx)
}

// getTimelineManager returns the active TimelineManager.
// Prefers TaskManager's timeline (Wotan-backed) when available,
// falls back to standalone HTTP-polling TimelineManager.
func (s *Server) getTimelineManager() *TimelineManager {
	if s.taskManager != nil {
		return s.taskManager.timelineManager
	}
	return s.timelineManager
}

// fetchTimelineFromTimeguru fetches the timeline via HTTP from Timeguru
func (s *Server) fetchTimelineFromTimeguru() error {
	// https with the deployment CA when UNHEADED_TLS_ENABLED=true.
	url := utls.BaseURL(s.config.TimeGuruAddr) + "/timeline"

	req, err := http.NewRequestWithContext(s.ctx, http.MethodGet, url, nil)
	if err != nil {
		return fmt.Errorf("fetch timeline: %w", err)
	}
	if s.minter != nil {
		authz, err := s.minter.AuthorizationHeader("timeguru")
		if err != nil {
			return fmt.Errorf("fetch timeline: service token: %w", err)
		}
		req.Header.Set("Authorization", authz)
	}
	client, err := utls.ClientFromEnv(10 * time.Second)
	if err != nil {
		return fmt.Errorf("fetch timeline: %w", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("fetch timeline: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("timeguru returned %d: %s", resp.StatusCode, string(body))
	}

	var result struct {
		Timeline *Timeline `json:"timeline"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return fmt.Errorf("decode timeline: %w", err)
	}

	if result.Timeline == nil {
		return fmt.Errorf("timeguru returned nil timeline")
	}

	tm := s.getTimelineManager()
	if tm == nil {
		return fmt.Errorf("no timeline manager available")
	}
	return tm.UpdateTimeline(result.Timeline)
}

// pollTimeguru periodically fetches timeline from Timeguru via HTTP.
// Used as fallback when Wotan is unavailable, or to seed initial data.
func (s *Server) pollTimeguru(ctx context.Context, interval time.Duration) {
	// Initial fetch
	if err := s.fetchTimelineFromTimeguru(); err != nil {
		log.Warn().Err(err).Str("addr", s.config.TimeGuruAddr).Msg("initial timeline fetch failed (will retry)")
	} else {
		tm := s.getTimelineManager()
		var count int
		if tm != nil {
			count = len(tm.GetTimelineTasks())
		}
		log.Info().Int("tasks", count).Msg("loaded timeline from Timeguru via HTTP")
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := s.fetchTimelineFromTimeguru(); err != nil {
				log.Warn().Err(err).Msg("timeline poll failed")
			}
		}
	}
}

// accessLog is the board's request log. It names the files of the page, and
// the health route the page and the timeline ask, as quiet.
func accessLog(next http.Handler, proxies httputil.Proxies) http.Handler {
	return httputil.AccessLogFunc(next, httputil.LogAccess(log), httputil.AccessConfig{
		Proxies:   proxies,
		Quiet:     []string{"/css/", "/js/", "/api/v1/health"},
		RequestID: getRequestID,
	})
}

// writable: there is a database (The Well) to write to, and the board has
// been read from it. Without one the board is read-only: writes used to go
// to memory, answer 201/200, and vanish on restart.
func (s *Server) writable() bool {
	store := s.store
	if s.taskManager != nil {
		store = s.taskManager.store
	}
	return store != nil && !s.boardCopy().hasFailed()
}

// refuseIfReadOnly answers 503 to a write when there is no database or the
// Well does not answer.
func (s *Server) refuseIfReadOnly(w http.ResponseWriter, r *http.Request) bool {
	switch r.Method {
	case http.MethodPost, http.MethodPut, http.MethodDelete:
	default:
		return false // reads, and methods the routers answer 405
	}
	st := s.boardState()
	if st.ReadOnly {
		writeReadOnly(w, st.Reason)
	}
	return st.ReadOnly
}

// storeReadFailed answers a failed store lookup: 404 when the task is not
// there, 500 when the store could not say. Every lookup error used to be a
// 404, so a database that was down reported each task as missing.
func storeReadFailed(w http.ResponseWriter, taskID string, err error) {
	if errors.Is(err, ErrStoreNotFound) {
		http.Error(w, "Task not found", http.StatusNotFound)
		return
	}
	log.Error().Err(err).Str("task_id", taskID).Msg("task store read failed")
	http.Error(w, "Internal server error", http.StatusInternalServerError)
}

// handleTasks routes task operations (GET, POST, PUT, DELETE)
func (s *Server) handleTasks(w http.ResponseWriter, r *http.Request) {
	if s.refuseWhileWaiting(w) || s.refuseIfReadOnly(w, r) {
		return
	}
	switch r.Method {
	case http.MethodGet:
		s.handleGetTasks(w, r)
	case http.MethodPost:
		s.handleCreateTask(w, r)
	case http.MethodPut:
		s.handleUpdateTask(w, r)
	case http.MethodDelete:
		s.handleDeleteTask(w, r)
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleGetTasks returns all tasks
func (s *Server) handleGetTasks(w http.ResponseWriter, r *http.Request) {
	var tasks interface{}
	var count int

	// Each source is accepted only when it actually has rows, and `count > 0`
	// is what decides that — NOT `tasks == nil`. GetAllTasks returns
	// make([]*Task, 0, n), so assigning it into an interface{} yields a
	// non-nil interface holding an empty slice: the old nil test never fired
	// and an empty source permanently shadowed every fallback below it. That
	// is the whole window between startup and Wotan's first delivery, and
	// again after a wotan restart drops subscriptions — the board reads zero
	// while the store still holds the tasks.
	if s.taskManager != nil {
		// Prefer Wotan-backed TaskManager
		if taskList := s.taskManager.GetAllTasks(); len(taskList) > 0 {
			tasks = taskList
			count = len(taskList)
		}
	}

	// The standalone board's copy of the Well, before the timeline: the page
	// reads the timeline's cards from their own route.
	if s.taskManager == nil {
		if cards := s.copy.all(); len(cards) > 0 {
			tasks, count = cards, len(cards)
		}
	}

	// Next: timeline tasks from direct Timeguru HTTP polling
	if count == 0 {
		if tm := s.getTimelineManager(); tm != nil {
			if timelineTasks := tm.GetTimelineTasks(); len(timelineTasks) > 0 {
				tasks = timelineTasks
				count = len(timelineTasks)
			}
		}
	}

	// Next: SQLite/Postgres store (L1 persistence). A read error used to be
	// skipped like an empty store, and the board answered 200 with no tasks.
	// Not when the board has been read from it: then no cards is the answer.
	if count == 0 && s.store != nil && !s.boardCopy().isLoaded() {
		storeTasks, err := s.store.GetAllTasks()
		if err != nil {
			log.Error().Err(err).Msg("task store read failed")
			http.Error(w, "Internal server error", http.StatusInternalServerError)
			return
		}
		if len(storeTasks) > 0 {
			tasks = storeTasks
			count = len(storeTasks)
		}
	}

	// Last resort: in-memory tasks
	if count == 0 {
		s.tasksMu.RLock()
		tasks = s.tasks
		count = len(s.tasks)
		s.tasksMu.RUnlock()
	}

	// Never encode a nil into "tasks": the board expects a JSON array, and
	// `null` is not one. Keyed on count, not `tasks == nil` — s.tasks above
	// may itself be a nil []Task, which lands in the interface as a non-nil
	// typed nil and slips straight past a nil check. Same trap as the
	// fallback chain; it is easy to fall into twice.
	if count == 0 {
		tasks = []Task{}
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]interface{}{
		"tasks": tasks,
		"count": count,
		"board": s.boardState(),
	})
}

// handleCreateTask creates a new task (POST)
func (s *Server) handleCreateTask(w http.ResponseWriter, r *http.Request) {
	// Parse request body
	var task Task
	if err := json.NewDecoder(r.Body).Decode(&task); err != nil {
		http.Error(w, fmt.Sprintf("Invalid JSON: %v", err), http.StatusBadRequest)
		return
	}

	// Validate input
	if err := validateTaskInput(&task); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	// TaskManager, else the store, else memory (insertTask, runbooks.go).
	if code, err := s.insertTask(r.Context(), &task); err != nil {
		if code == http.StatusServiceUnavailable {
			writeReadOnly(w, err.Error())
			return
		}
		http.Error(w, err.Error(), code)
		return
	}

	httputil.WriteJSON(w, http.StatusCreated, map[string]interface{}{
		"task": task,
	})
}

// handleTaskByID handles requests to /api/v1/tasks/:id
func (s *Server) handleTaskByID(w http.ResponseWriter, r *http.Request) {
	if s.refuseWhileWaiting(w) {
		return
	}
	// Extract task ID from path
	path := r.URL.Path
	prefix := "/api/v1/tasks/"
	if !strings.HasPrefix(path, prefix) {
		http.Error(w, "Invalid path", http.StatusBadRequest)
		return
	}
	taskID := strings.TrimPrefix(path, prefix)
	if taskID == "" {
		http.Error(w, "Task ID required", http.StatusBadRequest)
		return
	}

	// Special routes that look like task IDs
	switch taskID {
	case "deleted":
		s.handleDeletedTasks(w, r)
		return
	case "archived":
		s.handleArchivedTasks(w, r)
		return
	case "completed":
		s.handleCompletedTasks(w, r)
		return
	}

	if s.refuseIfReadOnly(w, r) {
		return
	}

	// Handle /tasks/:id/zhen-opt-in
	if strings.HasSuffix(taskID, zhenOptInSuffix) {
		s.handleZhenOptIn(w, r, strings.TrimSuffix(taskID, zhenOptInSuffix))
		return
	}

	// Handle /tasks/:id/restore
	if strings.HasSuffix(taskID, "/restore") {
		realID := strings.TrimSuffix(taskID, "/restore")
		s.handleRestoreTask(w, r, realID)
		return
	}

	switch r.Method {
	case http.MethodGet:
		s.handleGetTaskByID(w, r, taskID)
	case http.MethodPut:
		s.handleUpdateTaskByID(w, r, taskID)
	case http.MethodDelete:
		s.handleDeleteTaskByID(w, r, taskID)
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleGetTaskByID returns a single task
func (s *Server) handleGetTaskByID(w http.ResponseWriter, r *http.Request, taskID string) {
	if s.taskManager != nil {
		task, err := s.taskManager.GetTask(taskID)
		if err != nil {
			if err == ErrTaskNotFound {
				http.Error(w, "Task not found", http.StatusNotFound)
			} else {
				http.Error(w, "Internal server error", http.StatusInternalServerError)
			}
			return
		}
		s.writeTaskDetail(w, r, task)
		return
	}

	// Standalone + SQLite
	if s.store != nil {
		task, err := s.store.GetTask(taskID)
		if err != nil && !errors.Is(err, ErrStoreNotFound) {
			// The Well does not answer: the card as last read stays readable.
			if last := s.copy.get(taskID); last != nil {
				task, err = last, nil
			}
		}
		if err == nil && task != nil && (task.DeletedAt != nil || task.ArchivedAt != nil) {
			err = ErrStoreNotFound // off the board: only the Archive shows it
		}
		if err != nil {
			storeReadFailed(w, taskID, err)
			return
		}
		s.writeTaskDetail(w, r, task)
		return
	}

	// Fallback: in-memory
	s.tasksMu.RLock()
	var found *Task
	for _, t := range s.tasks {
		if t.ID == taskID {
			found = &t
			break
		}
	}
	s.tasksMu.RUnlock()
	if found == nil {
		http.Error(w, "Task not found", http.StatusNotFound)
		return
	}
	s.writeTaskDetail(w, r, found)
}

// handleCompletedTasks returns done tasks (still on board but accessible here too).
//
// Done is a status every store has, so this reads whichever holds the board.
// It used to read Postgres only and answer an empty list otherwise: on east
// (SQLite) it said 0 completed while the board had 9 done cards.
func (s *Server) handleCompletedTasks(w http.ResponseWriter, r *http.Request) {
	var all []Task
	switch {
	case s.boardCopy().isLoaded():
		for _, t := range s.boardCopy().all() {
			all = append(all, *t)
		}
	case s.store != nil:
		tasks, err := s.store.GetAllTasks()
		if err != nil {
			log.Error().Err(err).Msg("completed tasks: store read failed")
			http.Error(w, "Internal server error", http.StatusInternalServerError)
			return
		}
		all = tasks
	case s.taskManager != nil:
		for _, t := range s.taskManager.GetAllTasks() {
			all = append(all, *t)
		}
	default:
		s.tasksMu.RLock()
		all = append(all, s.tasks...)
		s.tasksMu.RUnlock()
	}
	out := []Task{}
	for _, t := range all {
		if t.Status == "done" {
			out = append(out, t)
		}
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]interface{}{"tasks": out, "count": len(out)})
}

// handleWebSocket handles WebSocket connections for real-time updates
func (s *Server) handleWebSocket(w http.ResponseWriter, r *http.Request) {
	// WebSocket upgrade handled by SSE for now (simpler, works everywhere)
	// Full WebSocket implementation can be added later
	s.handleSSE(w, r)
}

// validateTaskInput validates HTTP request task input
func validateTaskInput(task *Task) error {
	if task == nil {
		return errors.New("task cannot be nil")
	}
	if task.ID == "" {
		return errors.New("task.id is required")
	}
	if task.Title == "" {
		return errors.New("task.title is required")
	}
	if task.Status == "" {
		return errors.New("task.status is required")
	}

	// Validate ID format (alphanumeric + hyphens only)
	for _, r := range task.ID {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_') { //nolint:staticcheck // QF1001: De Morgan would invert allow-list to forbid-list — less readable for char validation
			return errors.New("task.id contains invalid characters (use alphanumeric, -, _)")
		}
	}

	if err := listName(task.ID); err != nil {
		return err
	}
	return tooLong(&task.Title, &task.Description, nil)
}

// listName refuses the ID of a card that could not be asked for: the lists
// under /api/v1/tasks/ (handleTaskByID) have it.
func listName(id string) error {
	switch id {
	case "deleted", "archived", "completed":
		return fmt.Errorf("task.id %q is the name of a list", id)
	}
	return nil
}

// Limits on what is typed into a card, in characters.
const (
	maxTitle       = 200
	maxDescription = 1000
)

// tooLong refuses a title or description over its limit; nil is a field not
// given. The Well holds longer ones, from its other writers: such a card
// (now, nil for none) can still be saved while its text does not grow.
func tooLong(title, description *string, now *Task) error {
	for _, f := range []struct {
		name string
		text *string
		max  int
		now  func(*Task) string
	}{
		{"title", title, maxTitle, func(t *Task) string { return t.Title }},
		{"description", description, maxDescription, func(t *Task) string { return t.Description }},
	} {
		if f.text == nil {
			continue
		}
		most := f.max
		if now != nil {
			most = max(most, utf8.RuneCountInString(f.now(now)))
		}
		if utf8.RuneCountInString(*f.text) > most {
			return fmt.Errorf("task.%s too long (max %d characters)", f.name, f.max)
		}
	}
	return nil
}

// maxSSEClients bounds open /api/v1/stream connections. Each holds a
// goroutine and a channel until the client hangs up, and the rate limit
// (120/min per address) does not bound how many stay open.
const maxSSEClients = 256

// defaultStreamLife ends a stream so that the page opens another: whether the
// caller may read the cards is asked when a stream is opened and not again, and
// a login, a session or a certificate may have ended since.
const defaultStreamLife = 5 * time.Minute

// streamEnds tells the page that this end is no fault; the browser opens the
// next stream after retry milliseconds.
const streamEnds = "retry: 500\nevent: stream.end\ndata: {}\n\n"

// handleSSE handles Server-Sent Events for real-time updates
func (s *Server) handleSSE(w http.ResponseWriter, r *http.Request) {
	// Check if client supports SSE
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "Streaming not supported", http.StatusInternalServerError)
		return
	}

	// Set SSE headers
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	// CORS origin set by corsMiddleware — no duplicate wildcard here

	// Create client channel
	clientCh := make(chan []byte, 10)

	s.sseMu.Lock()
	if len(s.sseClients) >= maxSSEClients {
		s.sseMu.Unlock()
		http.Error(w, "too many open streams", http.StatusServiceUnavailable)
		return
	}
	s.sseClients[clientCh] = true
	s.sseMu.Unlock()

	// Cleanup on disconnect
	defer func() {
		s.sseMu.Lock()
		delete(s.sseClients, clientCh)
		s.sseMu.Unlock()
	}()

	// The server's WriteTimeout is for one answer, and it cut every stream at
	// 30 s: a change in the seconds until the page came back was never shown.
	// Here it bounds each write instead, and none stands while the stream is
	// quiet: over HTTP/2 a deadline that passes ends the stream by itself.
	// A writer without deadlines (tests) has none to move.
	rc := http.NewResponseController(w)
	send := func(text string) {
		if s.config.WriteTimeout > 0 {
			_ = rc.SetWriteDeadline(time.Now().Add(s.config.WriteTimeout))
		}
		_, _ = io.WriteString(w, text) // a client that is gone ends the request's context
		flusher.Flush()
		_ = rc.SetWriteDeadline(time.Time{})
	}

	// Send initial tasks — prefer kanban cards (GetAllTasks) over timeline milestones
	var initialData []byte
	if s.taskManager != nil {
		// Wotan mode: send real kanban task cards
		allTasks := s.taskManager.GetAllTasks()
		if len(allTasks) > 0 {
			if b, err := json.Marshal(allTasks); err != nil {
				log.Error().Err(err).Msg("SSE: kanban tasks did not marshal")
			} else {
				initialData = b
				log.Info().Int("count", len(allTasks)).Msg("SSE sending kanban tasks (Wotan)")
			}
		}
	} else if cards := s.copy.all(); len(cards) > 0 {
		if b, err := json.Marshal(cards); err != nil {
			log.Error().Err(err).Msg("SSE: kanban tasks did not marshal")
		} else {
			initialData = b
		}
	} else if tm := s.getTimelineManager(); tm != nil {
		// Standalone mode: send timeline milestones as tasks
		timelineTasks := tm.GetTimelineTasks()
		if len(timelineTasks) > 0 {
			if b, err := json.Marshal(timelineTasks); err != nil {
				log.Error().Err(err).Msg("SSE: timeline tasks did not marshal")
			} else {
				initialData = b
				log.Info().Int("count", len(timelineTasks)).Msg("SSE sending timeline tasks (Timeguru HTTP)")
			}
		}
	}
	if initialData == nil {
		// Last resort: hardcoded fallback tasks
		s.tasksMu.RLock()
		b, err := json.Marshal(s.tasks)
		s.tasksMu.RUnlock()
		if err != nil {
			// An empty data line is not a task list: say so and end the stream.
			log.Error().Err(err).Msg("SSE: fallback tasks did not marshal")
			return
		}
		initialData = b
	}

	first := fmt.Sprintf("event: tasks\ndata: %s\n\n", initialData)
	if state, err := streamEvent(eventBoardState, s.boardState()); err == nil {
		first += fmt.Sprintf("data: %s\n\n", state)
	}
	send(first)

	// Keep-alive ticker
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	life := s.streamLife
	if life <= 0 {
		life = defaultStreamLife
	}
	end := time.NewTimer(life)
	defer end.Stop()

	// Wait for events or disconnect
	for {
		select {
		case <-end.C:
			send(streamEnds)
			return
		case <-r.Context().Done():
			return
		case msg, ok := <-clientCh:
			if !ok {
				return
			}
			event := fmt.Sprintf("data: %s\n\n", msg)
			if s.missedEvent(clientCh) {
				if reload, err := streamEvent(eventBoardReload, nil); err == nil {
					event += fmt.Sprintf("data: %s\n\n", reload)
				}
			}
			send(event)
		case <-ticker.C:
			send(": ping\n\n")
		}
	}
}

// kanbanCrit is the process's critical-alert tracker (ADR-147 Phase 8),
// set at startup and read by /health.
var kanbanCrit atomic.Pointer[critalert.Tracker]

// kanbanCritHealth is /health's critical_alerts detail (nil before the
// tracker starts). Phase 8 said kanban-app carried it; it did not.
func kanbanCritHealth() any {
	if t := kanbanCrit.Load(); t != nil {
		return t.Health()
	}
	return nil
}

// handleHealth returns health status
func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	timelineSubscribed := false
	if s.taskManager != nil {
		timelineSubscribed = s.taskManager.IsTimelineSubscribed()
	}

	timelineHTTP := false
	if tm := s.getTimelineManager(); tm != nil {
		timelineHTTP = tm.GetTimeline() != nil
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]interface{}{
		"status":              "healthy",
		"timestamp":           time.Now().UTC().Format(time.RFC3339),
		"version":             "0.1.0",
		"wotan_enabled":       s.taskManager != nil,
		"timeline_subscribed": timelineSubscribed,
		"timeline_http":       timelineHTTP,
		"timeguru_addr":       s.config.TimeGuruAddr,
		"well":                s.wellState(),
		"well_queued":         s.taskManager.WellQueued(),
		"critical_alerts":     kanbanCritHealth(),
	})
}

// handleMetrics returns Prometheus-style metrics
func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")

	// A Server built as a struct literal (tests, embedding callers) has no
	// registry. Guard rather than dereference: a nil-pointer panic here does
	// not lose one series, it takes the whole /metrics endpoint down.
	// #nosec G104 -- response already committed; a write failure cannot reach the client
	//
	// The default registry rides along: go_*, process_* and what linked
	// libraries register at load (pkg/wotan-client) never reached this
	// scrape before ADR-094 step 5. GatherAll skips a nil registry.
	// The log publisher's counters are in s.registry (SetLogPublisher).
	_ = metrics.GatherAll(w, s.registry, metrics.DefaultRegistry)
}

// handleTimeline returns the current timeline data
func (s *Server) handleTimeline(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	tm := s.getTimelineManager()
	if tm == nil {
		http.Error(w, "Timeline not available", http.StatusServiceUnavailable)
		return
	}

	timeline := tm.GetTimeline()

	w.Header().Set("Content-Type", "application/json")

	if timeline == nil {
		httputil.WriteJSON(w, http.StatusOK, map[string]interface{}{
			"timeline": nil,
			"message":  "No timeline data available yet. Waiting for Timeguru updates.",
		})
		return
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]interface{}{
		"timeline": timeline,
	})
}

// handleTimelineCards returns timeline data converted to Kanban cards
func (s *Server) handleTimelineCards(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var tasks interface{}
	var count int
	source := "timeline"

	// Try Wotan-backed TaskManager first
	if s.taskManager != nil {
		timelineTasks := s.taskManager.GetTimelineTasks()
		if len(timelineTasks) > 0 {
			tasks = timelineTasks
			count = len(timelineTasks)
			source = "timeline-wotan"
		}
	}

	// Fallback: standalone TimelineManager (direct Timeguru HTTP)
	if tasks == nil {
		if tm := s.getTimelineManager(); tm != nil {
			timelineTasks := tm.GetTimelineTasks()
			if len(timelineTasks) > 0 {
				tasks = timelineTasks
				count = len(timelineTasks)
				source = "timeline-http"
			}
		}
	}

	// No timeline: no timeline cards. This used to answer with the board's
	// own tasks (source "fallback"), which the board merges with
	// /api/v1/tasks and then announces "Timeline Loaded: Kanban is tracking
	// its own timeline". On east, where timeguru has no timeline, every page
	// load said so over the same 64 tasks.
	if tasks == nil {
		tasks = []*Task{}
		source = "none"
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]interface{}{
		"tasks":  tasks,
		"count":  count,
		"source": source,
	})
}

func streamEvent(eventType string, data interface{}) ([]byte, error) {
	return json.Marshal(map[string]interface{}{"type": eventType, "data": data})
}

// broadcastUpdate sends an update to all SSE clients
func (s *Server) broadcastUpdate(eventType string, data interface{}) {
	if t, ok := data.(*Task); ok && eventType == "task.deleted" {
		// The stream is public and a deleted card is not: name it only.
		data = map[string]interface{}{"id": t.ID, "updated_at": t.UpdatedAt}
	}
	msg, err := streamEvent(eventType, data)
	if err != nil {
		log.Error().Err(err).Msg("Failed to marshal broadcast message")
		return
	}

	s.sseMu.Lock()
	defer s.sseMu.Unlock()

	for ch := range s.sseClients {
		select {
		case ch <- msg:
		default:
			s.sseClients[ch] = false // full: its page reads the board again
		}
	}
}

// missedEvent reports, once, that a client whose queue has room again lost
// an event while it was full.
func (s *Server) missedEvent(ch chan []byte) bool {
	s.sseMu.Lock()
	defer s.sseMu.Unlock()
	if upToDate, open := s.sseClients[ch]; !open || upToDate || len(ch) > 0 {
		return false
	}
	s.sseClients[ch] = true
	return true
}

func main() {
	cmdline.Parse(cmdline.Spec{
		Name:    "kanban-app",
		Purpose: "Serve the Kingdom Kanban board (the Crest) and its API.",
		Details: "Configured by environment: PORT, KANBAN_LISTEN, TIMEGURU_ADDR, WOTAN_ADDR, WOTAN_GRPC_ADDR.",
	})
	wotanClient.InitServiceIdentity("kanban-app") // ADR-103 §6: every Wotan call carries kanban-app's service token
	// Settings that would stop the start are read before anything is opened:
	// the handler is built late here, after the Well and Wotan (Start).
	httputil.RequireReadySettings("kanban")
	if _, err := freshnessInterval(); err != nil {
		fmt.Fprintf(os.Stderr, "kanban-app: %v; refusing to start\n", err)
		os.Exit(1)
	}
	if _, err := wellPollInterval(); err != nil {
		fmt.Fprintf(os.Stderr, "kanban-app: %v; refusing to start\n", err)
		os.Exit(1)
	}
	// Setup logging - use Kingdom's native logger
	log = logger.NewWithConfig(logger.Config{
		Level:         logger.MustStart("kanban-app"),
		TimeFormat:    time.RFC3339,
		CallerEnabled: true,
		ConsoleMode:   true,
		Output:        os.Stderr,
	})

	// Load config
	port := getEnv("PORT", "20001")
	listen, err := httputil.ListenSetting("KANBAN_LISTEN", port)
	if err != nil {
		fmt.Fprintf(os.Stderr, "kanban-app: %v; refusing to start\n", err)
		os.Exit(1)
	}
	cfg := Config{
		Port:            port,
		Listen:          listen,
		TimeGuruAddr:    getEnv("TIMEGURU_ADDR", "localhost:19000"),
		WotanAddr:       getEnv("WOTAN_ADDR", "localhost:18000"),
		ReadTimeout:     30 * time.Second,
		WriteTimeout:    30 * time.Second,
		ShutdownTimeout: 10 * time.Second,
		BasePath:        getEnv(basePathEnv, ""),
	}

	// Transport config — unified env-based configuration
	transportCfg := transport.DefaultConfig()
	transport.ConfigFromEnv(&transportCfg)

	// Override transport config with service-level WotanAddr if set
	if cfg.WotanAddr != "" {
		transportCfg.WotanHTTPAddr = "http://" + cfg.WotanAddr
	}

	// Health server — dual-protocol health tracking
	healthSrv := transport.NewHealthServer("kanban-app")

	// WOTAN_ADDR = HTTP control plane (subscribe, publish, the polling
	// fallback); WOTAN_GRPC_ADDR = gRPC streams. The process's one Wotan
	// client (ADR-147 Phase 7) carries tasks.*, timeline.updates, runbook
	// progress, log forwarding, discovery and health reports.
	wotanGRPCAddr := getEnv("WOTAN_GRPC_ADDR", "localhost:18001")
	if wotanGRPCAddr != "" {
		transportCfg.WotanGRPCAddr = wotanGRPCAddr
	}
	wc, wcErr := transport.NewWotanClient(transportCfg)
	if wcErr != nil {
		log.Warn().Err(wcErr).Msg("Wotan client: log forwarding, discovery and health reports off")
	}

	// Log aggregation publisher — forwards structured logs to Wotan
	var logConn transport.Connection
	if cfg.WotanAddr != "" && wc != nil {
		var err error
		if logConn, err = logagg.Connect(context.Background(), wc, transportCfg.WotanHTTPAddr, "kanban-app"); err != nil {
			// best-effort: logs stay local, but say why so a nil here is not silent
			log.Warn().Err(err).Msg("log aggregation: no transport connection; logs not forwarded")
			logConn = nil
		}
	}
	logPublisher := logagg.NewPublisher("kanban-app", logConn)
	if logPublisher.Enabled() {
		// LoggerHook forwards the entry's structured fields too; going
		// through Publisher.Run passed the message alone.
		log.AddHook(logPublisher.LoggerHook())
		log.Info().Msg("Log forwarding to Wotan enabled via logagg publisher")
	}

	// Service discovery: announced on Wotan's system.discovery topic (best-effort)
	discoveryCtx, discoveryCancel := context.WithCancel(context.Background())
	defer discoveryCancel()
	kanbanCrit.Store(critalert.Attach(discoveryCtx, wc, "kanban-app")) // ADR-147 Phase 8
	discovery.Start(discoveryCtx, wc, "kanban-app", ports.PortOf(listen[0], ports.KanbanApp))
	healthreport.StartService(discoveryCtx, wc, "kanban-app", healthreport.HealthURL(listen[0], ports.PortOf(listen[0], ports.KanbanApp))) // ADR-029: a vote on Akira's ballot

	// Wotan for tasks (WOTAN_ENABLED=false: standalone mode, no Wotan).
	var server *Server
	wotanEnabled := getEnv("WOTAN_ENABLED", "true") == "true"

	if wotanEnabled {
		log.Info().
			Str("wotan_http", cfg.WotanAddr).
			Str("wotan_grpc", wotanGRPCAddr).
			Msg("Initializing Wotan client")

		var busClient WotanClient
		err := wcErr
		transportName := ""
		if wc != nil {
			busClient = wc
			transportName = wc.Health().Transport
		}

		if transportName != "" {
			log.Info().Str("transport", transportName).Msg("Wotan transport selected")
		}

		if err != nil {
			log.Error().
				Err(err).
				Msg("Failed to create Wotan client, falling back to standalone mode")
			healthSrv.SetGRPCStatus(false)
			server = NewServer(cfg)
		} else {
			// The task store is the Well, through one gate that waits for
			// it (well_wait.go): one start path with NewServer's.
			gate := newWellGate()
			openWell(context.Background(), gate)
			var initErr error
			server, initErr = serverWithWotan(cfg, busClient, gate, 10*time.Second)
			if initErr != nil {
				log.Error().Err(initErr).Msg("TaskManager did not start, falling back to standalone mode")
				healthSrv.SetGRPCStatus(false)
			} else {
				log.Info().
					Str("transport", transportName).
					Msg("Wotan integration enabled with persistent store")
			}
		}
	} else {
		log.Warn().Msg("Wotan disabled, running in standalone mode")
		server = NewServer(cfg)
	}

	// Wire transport health server into the kanban server
	server.healthSrv = healthSrv

	// kanban-app's own key mints the tokens its Timeguru calls carry
	// (ADR-103), set before the pollers below start. Without a key the
	// calls go anonymous, and a Timeguru with auth on answers 401.
	if m, err := auth.LoadServiceAuthConfig("kanban-app").ServiceTokenMinter(); err != nil {
		log.Warn().Err(err).Msg("no service key: calls to timeguru go without a token")
	} else {
		server.minter = m
	}

	// Start Timeguru HTTP polling ONLY in standalone mode.
	// When Wotan integration is active, timeline updates arrive via
	// the timeline.updates subscription — no polling needed.
	pollCtx, pollCancel := context.WithCancel(context.Background())
	if server.taskManager == nil {
		go server.pollTimeguru(pollCtx, 30*time.Second)
		log.Info().Msg("Timeguru HTTP polling enabled (standalone mode)")
	} else {
		// Wotan carries the notification; the content still comes over HTTP.
		// Wire the refetch, and fetch once now so a freshly started board does
		// not wait for timeguru's next file change to show anything.
		server.taskManager.timelineManager.SetRefetch(server.fetchTimelineFromTimeguru)
		go func() {
			for attempt := 1; attempt <= 5; attempt++ {
				if err := server.fetchTimelineFromTimeguru(); err == nil {
					log.Info().Msg("initial timeline fetched from Timeguru")
					return
				} else if attempt == 5 {
					log.Warn().Err(err).Msg("initial timeline fetch failed; waiting for a timeline.updates notification")
				}
				time.Sleep(time.Duration(attempt) * 2 * time.Second)
			}
		}()
		log.Info().Msg("Timeguru HTTP polling disabled (Wotan notifies; content fetched on notification)")
	}

	// Every construction branch above converges here, so attach once.
	if err := server.SetLogPublisher(logPublisher); err != nil {
		log.Warn().Err(err).Msg("log forwarding counters not served on /metrics")
	}

	// When the board last changed, asked of the Well (freshness.go).
	if err := server.watchBoardFreshness(); err != nil {
		log.Fatal().Err(err).Msg("refusing to start")
	}

	// What other writers change in the Well (wellsync.go).
	if err := server.watchWell(); err != nil {
		log.Fatal().Err(err).Msg("refusing to start")
	}

	// Start server in goroutine
	go func() {
		if err := server.Start(); err != nil && err != http.ErrServerClosed {
			log.Fatal().Err(err).Msg("Server failed")
		}
	}()

	// Wait for interrupt signal
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit

	log.Info().Msg("Shutting down server...")

	// Stop timeline polling
	pollCancel()

	// Graceful shutdown
	ctx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()

	if err := server.Shutdown(ctx); err != nil {
		log.Error().Err(err).Msg("Server forced to shutdown")
	}

	// Close TaskManager if present
	if server.taskManager != nil {
		if err := server.taskManager.Close(); err != nil {
			log.Error().Err(err).Msg("Failed to close TaskManager")
		}
	}

	// Close SQLite store if present
	if server.store != nil {
		if err := server.store.Close(); err != nil {
			log.Error().Err(err).Msg("Failed to close SQLite store")
		} else {
			log.Info().Msg("SQLite store closed cleanly")
		}
	}

	log.Info().Msg("Server exited")
}

func getEnv(key, fallback string) string {
	if value, ok := os.LookupEnv(key); ok {
		return value
	}
	return fallback
}
