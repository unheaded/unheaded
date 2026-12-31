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

// Package main provides the entry point for the dashboard backend service.
// The dashboard backend aggregates metrics, health status, and events from all
// Kingdom services and serves them via REST API and WebSocket streaming.
//
// Endpoints:
//   - GET /health - Health check
//   - GET /ready - Readiness check
//   - GET /metrics - Prometheus metrics
//   - GET /api/v1/metrics - Aggregated metrics from all services
//   - POST /api/v1/metrics/query - Query specific metrics
//   - GET /api/v1/services - Service status list
//   - GET /api/v1/services/{name} - Service details
//   - GET /api/v1/events - Recent events
//   - GET /api/v1/events/summary - Event summary
//   - GET /api/v1/health - System health overview
//   - GET /api/v1/health/{name} - Service health details
//   - GET /api/v1/flows - Packet flow info
//   - GET /api/v1/topology - hosts, services and which service is on which
//     host (read-only, admin and operator; ADR-076 as re-scoped)
//   - GET /api/v1/crypto/summary - the crypto tile: certificate ends, key
//     ages against the policy's limits, links against the inventory,
//     classical key exchange (ADR-160)
//   - GET /api/v1/stats - Dashboard statistics
//   - WS /ws - WebSocket for real-time updates
//   - WS /ws/metrics - WebSocket for metrics streaming
//   - POST /auth/login, GET /auth/me, POST /auth/logout - browser login
//     (AUTH_ENABLED=true with AUTH_ISSUER_URL; pkg/bff, ADR-103 §4)
//   - POST /api/v1/compliance/profile - bind a host to a profile (operator)
//   - GET /api/v1/verdicts - the third-party register, live from Tyrin
//     (read-only; ADR-113, ADR-163)
package main

import (
	"context"
	"embed"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	ebpfPkg "unheaded/cmd/dashboard-backend/internal/ebpf"
	"unheaded/cmd/dashboard-backend/internal/events"
	"unheaded/cmd/dashboard-backend/internal/health"
	"unheaded/cmd/dashboard-backend/internal/logs"
	"unheaded/cmd/dashboard-backend/internal/logsource"
	"unheaded/cmd/dashboard-backend/internal/names"
	"unheaded/cmd/dashboard-backend/internal/server"
	"unheaded/cmd/dashboard-backend/internal/websocket"
	"unheaded/pkg/cmdline"
	"unheaded/pkg/critalert"
	"unheaded/pkg/discovery"
	"unheaded/pkg/healthreport"
	"unheaded/pkg/httputil"
	"unheaded/pkg/logagg"
	"unheaded/pkg/logger"
	"unheaded/pkg/ports"
	"unheaded/pkg/transport"
	wotanClient "unheaded/pkg/wotan-client"
)

// Embed the dashboard static files into the binary so it works
// regardless of the working directory.
//
//go:embed static/*
var staticFiles embed.FS

var (
	// Version information (set by build)
	Version   = "0.1.0"
	BuildTime = "unknown"
	GitCommit = "unknown"
)

var (
	listenAddr    = flag.String("listen", ports.DefaultAddr(ports.DashboardBackend), "HTTP listen address")
	wotanAddr     = flag.String("wotan", "", "Wotan HTTP address (host:port); default WOTAN_ADDR, then localhost:18000")
	wotanGRPCAddr = flag.String("wotan-grpc-addr", "", "Wotan gRPC address for TopicStream (enables real eBPF events)")
	debug         = flag.Bool("debug", false, "older name of LOG_LEVEL=debug")
	jsonLogs      = flag.Bool("json", false, "Output logs in JSON format")

	// Health settings
	healthInterval = flag.Duration("health-interval", 15*time.Second, "Health check interval")
	healthTimeout  = flag.Duration("health-timeout", 5*time.Second, "Health check timeout")

	// WebSocket settings
	maxConnections = flag.Int("max-connections", 100, "Maximum WebSocket connections")

	// WebSocket allowed origins for LAN access
	wsAllowedOrigins = flag.String("ws-allowed-origins", "", "Comma-separated WebSocket allowed origins (empty=same origin only)")

	// Service endpoint overrides — defaults to 127.0.0.1 (localhost).
	// Use --services-file to override with LXD IPs or other endpoints.
	servicesFile = flag.String("services-file", "", "Path to services endpoint file (name=host:port per line)")

	// Every metric the page shows is read from VictoriaMetrics (ADR-147
	// decision 9); the dashboard keeps no series of its own.
	vmURL = flag.String("vm-url", "", "VictoriaMetrics base URL every metric is read from (e.g. http://victoria:8428)")

	// Compliance crosswalk (ADR-097)
	complianceRoot     = flag.String("compliance-root", "", "Directory holding compliance/catalog/ (empty: /api/v1/compliance/* answer 503)")
	complianceEvidence = flag.String("compliance-evidence", "", "Evidence file from cmd/compliance-evidence (default <compliance-root>/var/compliance/evidence.json)")

	mapRecord = flag.String("map-record", "", "File cmd/chronicle writes for the map page (empty: /api/v1/map answers 503)")

	// /ready asks the Well, Wotan and VictoriaMetrics; it needs no login, so
	// its answer is kept for a moment.
	readyTimeout = flag.Duration("ready-timeout", time.Second, "longest one /ready check of a dependency may take")
	readyCache   = flag.Duration("ready-cache", 5*time.Second, "how long a /ready answer is kept before the dependencies are asked again")
	energyCache  = flag.Duration("llm-energy-cache", time.Minute, "how long /api/v1/llm/energy keeps an answer before the Well's view llm_energy_daily is read again (ADR-120)")

	// Browser login (ADR-103 §4, pkg/bff): AUTH_ENABLED=true + AUTH_ISSUER_URL.
	devPlaintext = flag.Bool("dev-plaintext", false, "compose before internal TLS only: login cookie without Secure, issuer over plain http (also AUTH_BFF_DEV_PLAINTEXT=true)")
)

func main() {
	cmdline.Parse(cmdline.Spec{
		Name:     "dashboard-backend",
		Purpose:  "Serve the Kingdom dashboard API and WebSocket feed.",
		Examples: []string{"dashboard-backend", "dashboard-backend --listen :20000 --services-file services.yaml"},
	})
	// A host without Wotan says so (DASHBOARD_WOTAN=absent,
	// wiki/Service-Dashboard-Backend.md): no client, no subscription, and
	// /ready names the bus "absent". Nothing else means it: an address that
	// is empty or does not answer is a bus that is down.
	wotanAbsent, wotanSettingErr := server.WotanAbsentFromEnv()
	if !wotanAbsent {
		wotanClient.InitServiceIdentity("dashboard-backend") // ADR-103 §6: every Wotan call carries dashboard-backend's service token
	}

	// Setup logging using Kingdom's native logger
	older := logger.Older{Name: "--debug"}
	if *debug {
		older.Value = "debug"
	}
	logger.MustStart("dashboard-backend", older)
	logConfig := logger.DefaultConfig() // the level is LOG_LEVEL's
	if !*jsonLogs {
		logConfig.ConsoleMode = true
		logConfig.ColorEnabled = true
	}
	logConfig.CallerEnabled = *debug

	log := logger.NewWithConfig(logConfig)

	log.Info().
		Str("service", "dashboard-backend").
		Str("version", Version).
		Str("build_time", BuildTime).
		Str("git_commit", GitCommit).
		Msg("starting dashboard backend")

	// A value that is not "absent", or the setting beside a Wotan address,
	// stops the start.
	if wotanSettingErr == nil {
		wotanSettingErr = absentConflict(wotanAbsent, *wotanAddr, *wotanGRPCAddr, os.Getenv)
	}
	if wotanSettingErr != nil {
		log.Fatal().Err(wotanSettingErr).Msg("wotan setting")
	}

	// Initialize transport configuration
	transportCfg := transport.DefaultConfig()
	transport.ConfigFromEnv(&transportCfg)
	if *wotanAddr != "" {
		transportCfg.WotanHTTPAddr = "http://" + *wotanAddr
	}
	// Every HTTP client below uses this resolved address. The flag used to
	// default to localhost:18001, the gRPC port: under the systemd unit
	// (no --wotan) every HTTP subscribe failed "malformed HTTP response".
	wotanHTTP := transportCfg.WotanHTTPAddr
	if *wotanGRPCAddr != "" {
		transportCfg.WotanGRPCAddr = *wotanGRPCAddr
	}
	if wotanAbsent {
		wotanHTTP = "" // the defaults name a bus this host does not have
	}

	// Create transport health server
	healthSrv := transport.NewHealthServer("dashboard-backend")

	if !wotanAbsent { // absent: the server says so, once (Start)
		log.Info().
			Str("grpc_addr", transportCfg.WotanGRPCAddr).
			Str("http_addr", transportCfg.WotanHTTPAddr).
			Str("transport", string(transportCfg.Type)).
			Msg("transport config initialized")
	}

	// The process's one Wotan client (ADR-147 Phase 7): the eBPF ingestor,
	// the event streamer, the health persister, log forwarding, discovery
	// and health reports share it. A live view: streams start at the live
	// position, not with Wotan's held history.
	wc, err := wotanClientFor(wotanAbsent, transportCfg)
	switch {
	case err != nil:
		log.Warn().Err(err).Msg("Wotan client: events, eBPF ingestion, health persistence, log forwarding, discovery and health reports off")
		healthSrv.SetGRPCStatus(false)
	case wc != nil:
		defer func() { _ = wc.Close() }() // process exit: nothing buffered that a close error could lose
	}

	// Log aggregation publisher — forwards structured logs to Wotan
	var logConn transport.Connection
	if wotanHTTP != "" && wc != nil {
		var err error
		if logConn, err = logagg.Connect(context.Background(), wc, transportCfg.WotanHTTPAddr, "dashboard-backend"); err != nil {
			// best-effort: logs stay local, but say why so a nil here is not silent
			log.Warn().Err(err).Msg("log aggregation: no transport connection; logs not forwarded")
			logConn = nil
		}
	}
	logPublisher := logagg.NewPublisher("dashboard-backend", logConn)
	log.AddHook(logPublisher.LoggerHook())
	defer logPublisher.Close()

	// Load service endpoint overrides
	serviceEndpoints, err := loadServiceEndpoints(*servicesFile)
	if err != nil {
		log.Fatal().Err(err).Str("file", *servicesFile).Msg("failed to load services file")
	}
	if len(serviceEndpoints) > 0 {
		log.Info().Int("count", len(serviceEndpoints)).Msg("loaded service endpoint overrides")
		for name, addr := range serviceEndpoints {
			log.Info().Str("service", name).Str("addr", addr).Msg("service endpoint")
		}
	}

	// Create embedded static filesystem (strips the "static/" prefix)
	dashboardFS, err := fs.Sub(staticFiles, "static")
	if err != nil {
		log.Fatal().Err(err).Msg("failed to create static filesystem")
	}

	// Create server config
	config := &server.Config{
		ListenAddr:   *listenAddr,
		WotanAddr:    wotanHTTP,
		WotanClient:  wc,
		WotanAbsent:  wotanAbsent,
		ServiceName:  "dashboard-backend",
		ReadTimeout:  30 * time.Second,
		WriteTimeout: 30 * time.Second,

		WebSocketConfig: &websocket.Config{
			MaxConnections: *maxConnections,
			ReadTimeout:    60 * time.Second,
			WriteTimeout:   10 * time.Second,
			PingInterval:   30 * time.Second,
			BufferSize:     256,
			MaxMessageSize: 65536,
			AllowedOrigins: parseAllowedOrigins(*wsAllowedOrigins),
		},

		HealthConfig: &health.Config{
			PollInterval:      *healthInterval,
			PollTimeout:       *healthTimeout,
			RetentionPeriod:   24 * time.Hour,
			MaxHistory:        1000,
			FailureThreshold:  3,
			RecoveryThreshold: 2,
		},

		EventsConfig: &events.Config{
			WotanAddr:         wotanHTTP,
			Client:            wc,
			Absent:            wotanAbsent,
			ServiceName:       "dashboard-backend",
			Topics:            getEventTopics(),
			BufferSize:        1000,
			RetentionPeriod:   1 * time.Hour,
			ReconnectInterval: 5 * time.Second,
		},

		ServiceEndpoints: serviceEndpoints,
		StaticFS:         dashboardFS,
		VMUrl:            *vmURL,
		ComplianceRoot:   *complianceRoot,
		MapRecord:        *mapRecord,
		DevPlaintext:     *devPlaintext,
		ReadyTimeout:     *readyTimeout,
		ReadyCache:       *readyCache,
		LLMEnergyCache:   *energyCache,
		ComplianceEvidence: func() string {
			if *complianceEvidence != "" || *complianceRoot == "" {
				return *complianceEvidence
			}
			return filepath.Join(*complianceRoot, "var", "compliance", "evidence.json")
		}(),
	}

	// eBPF ingestor on the resolved Wotan gRPC address (flag, then
	// WOTAN_GRPC_ADDR, then the transport default). It used to need the flag
	// or env explicitly, so the deb (no dashboard.env) never started it and
	// /api/v1/flows and /api/v1/ebpf/* stayed dead on east.
	if wc != nil {
		ingestorConfig := ebpfPkg.DefaultIngestorConfig()
		config.EBPFIngestor = ebpfPkg.NewIngestor(ingestorConfig, wc, log)
		log.Info().Str("grpc_addr", transportCfg.WotanGRPCAddr).Msg("eBPF event ingestor configured on the process's Wotan client")
	}

	// Start server
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// What the flows page calls each address (ADR-161).
	if config.Hosts, err = names.HostsFromEnv(); err != nil {
		log.Fatal().Err(err).Msg("hosts")
	}
	if config.Names, err = flowNames(ctx, wc, config.Hosts, log); err != nil {
		log.Fatal().Err(err).Msg("flow names")
	}

	// The log viewer's store (ADR-164). Without one the page says so; a
	// setting that is wrong stops the start.
	if config.LogSettings, err = logs.SettingsFromEnv(); err != nil {
		log.Fatal().Err(err).Msg("log viewer settings")
	}
	switch src, err := logsource.FromEnv(); {
	case errors.Is(err, logsource.ErrNotConfigured):
		log.Warn().Msg("log viewer: no log store (" + logsource.EnvURL + " and " + logsource.EnvPassword + " are not both set)")
	case err != nil:
		log.Fatal().Err(err).Msg("log viewer")
	default:
		config.LogSource = src
	}

	// Create server
	srv, err := server.NewServer(config, log)
	if err != nil {
		log.Fatal().Err(err).Msg("failed to create server")
	}

	// Surface log-forwarding health at /metrics. Without this the publisher's
	// drop counter exists but nothing scrapes it, so a service shedding logs
	// looks exactly like one with nothing to say.
	if err := srv.RegisterCollectors(logPublisher.Collectors()...); err != nil {
		log.Warn().Err(err).Msg("failed to register logagg collectors")
	}

	// Service discovery registration
	joinBus(ctx, wotanAbsent, wc, *listenAddr)

	// Profiling. Off unless PPROF_ADDR is set, and it must be a loopback address
	// (anything else is refused): reach it inside the container with
	// `docker exec ... wget -O- http://127.0.0.1:6060/debug/pprof/heap`.
	// Added 2026-09-21 when the backend was found OOM-killing itself under the demo injector with no way to see why: the
	// only heap evidence available was a SIGQUIT dump, which kills the process.
	// net/http/pprof is NOT registered on the main mux, so nothing is exposed on
	// :20000.
	if addr := os.Getenv("PPROF_ADDR"); addr != "" {
		if err := httputil.StartPprof(addr); err != nil {
			log.Fatal().Err(err).Msg("pprof listener")
		}
		log.Warn().Str("addr", addr).Msg("pprof listener enabled — not for production")
	}

	if err := srv.Start(ctx); err != nil {
		log.Fatal().Err(err).Msg("failed to start server")
	}

	log.Info().
		Str("addr", *listenAddr).
		Str("wotan", wotanHTTP).
		Int("max_connections", *maxConnections).
		Str("vm_url", *vmURL).
		Dur("health_interval", *healthInterval).
		Msg("dashboard backend running")

	// Wait for interrupt signal
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)

	sig := <-sigChan
	log.Info().
		Str("signal", sig.String()).
		Msg("shutdown signal received")

	// Cancel context to signal all goroutines
	cancel()

	// Graceful shutdown with timeout
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer shutdownCancel()

	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Error().Err(err).Msg("shutdown error")
		os.Exit(1)
	}

	log.Info().Msg("dashboard backend stopped")
}

// wotanClientFor is the process's one Wotan client (ADR-147 Phase 7), or none
// on a host that says it has no bus. A live view: streams start at the live
// position, not with Wotan's held history.
func wotanClientFor(absent bool, cfg transport.Config) (*wotanClient.Client, error) {
	if absent {
		return nil, nil
	}
	return transport.NewWotanClient(cfg, wotanClient.WithLiveStreams())
}

// joinBus makes the process a member of the bus: the critical-alert state
// on /metrics (ADR-147 Phase 8), its announcement on system.discovery, and
// its vote on Akira's ballot (ADR-029). On a host that says it has no bus it
// does none of them: there is nobody to hear, to announce to or to report
// to, the start has said so once, and no "ok" is claimed about alerts that
// nobody could send.
func joinBus(ctx context.Context, absent bool, wc *wotanClient.Client, listen string) {
	if absent {
		return
	}
	port := ports.PortOf(listen, ports.DashboardBackend)
	critalert.Attach(ctx, wc, "dashboard-backend")
	discovery.Start(ctx, wc, "dashboard-backend", port)
	healthreport.StartService(ctx, wc, "dashboard-backend", healthreport.HealthURL(listen, port))
}

// absentConflict refuses DASHBOARD_WOTAN=absent beside a Wotan address: the
// host has a bus or it has none, and whoever wrote both is asked which.
func absentConflict(absent bool, flagAddr, flagGRPCAddr string, getenv func(string) string) error {
	if !absent {
		return nil
	}
	var set []string
	if flagAddr != "" {
		set = append(set, "--wotan")
	}
	if flagGRPCAddr != "" {
		set = append(set, "--wotan-grpc-addr")
	}
	for _, k := range []string{"WOTAN_ADDR", "WOTAN_HTTP_ADDR", "WOTAN_GRPC_ADDR"} {
		if getenv(k) != "" {
			set = append(set, k)
		}
	}
	if len(set) == 0 {
		return nil
	}
	return fmt.Errorf("%s=%s beside %s: a host has Wotan or it has none; remove one", server.EnvWotan, server.WotanAbsentValue, strings.Join(set, ", "))
}

// parseAllowedOrigins splits a comma-separated origins string.
// Returns nil when input is empty: only the page's own origin is allowed then.
func parseAllowedOrigins(origins string) []string {
	if origins == "" {
		return nil
	}
	parts := strings.Split(origins, ",")
	result := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			result = append(result, p)
		}
	}
	if len(result) == 0 {
		return nil
	}
	return result
}

// flowNames builds the resolver of the flows page: the known hosts, Docker's
// reverse answers, and, when DASHBOARD_NAMES_NETWORKS says from where, the
// services that announce themselves on system.discovery (read on the process's
// one Wotan client). Without it the topic is not asked for: what Docker and
// the hosts' list do not name, an announcement rarely does.
func flowNames(ctx context.Context, wc *wotanClient.Client, hosts []names.Host, log *logger.Logger) (*names.Resolver, error) {
	cfg, err := names.FromEnv()
	if err != nil {
		return nil, err
	}
	var services func() []discovery.ServiceEntry
	if wc != nil && cfg.Announced {
		reg, err := discovery.Watch(ctx, wc, "dashboard-backend", flowAdmit(cfg))
		if err != nil {
			return nil, err
		}
		services = reg.ResolveAll
	}
	resolvConf, _ := os.ReadFile("/etc/resolv.conf") // without one: not Docker's resolver
	lookup := names.DockerLookup(resolvConf)
	if cfg.OwnUnknown != nil && lookup != nil {
		log.Warn().Err(cfg.OwnUnknown).Msg("flow names: no container is named")
	}
	log.Info().Int("max", cfg.Max).Dur("ttl", cfg.TTL).Dur("negative_ttl", cfg.NegativeTTL).Int("lookups_per_sec", cfg.LookupsPerSecond).
		Strs("networks", prefixes(cfg.Networks)).Bool("discovery", services != nil).Bool("docker_dns", lookup != nil).Int("hosts", len(hosts)).Msg("flow names")
	return names.New(cfg, hosts, services, lookup), nil
}

// flowAdmit takes announcements from the networks in use, with an address and
// no hostname. A hostname would be asked of Docker's resolver, which passes
// what it does not know on to the host's DNS servers: whoever may announce
// could send names there.
func flowAdmit(cfg names.Config) discovery.Admit {
	return discovery.Admit{AllowSubnets: cfg.Networks, Resolve: names.NoHostnames}
}

func prefixes(ps []netip.Prefix) []string {
	out := make([]string, 0, len(ps))
	for _, p := range ps {
		out = append(out, p.String())
	}
	return out
}

// getEventTopics returns the list of Wotan topics to subscribe to
func getEventTopics() []string {
	return []string{
		// Only what a running binary publishes (ADR-147 Phase 7, Step 112):
		// metrics.*, health.*, alerts.*, decisions.*, state.* and
		// architecture.* had no publisher once the role services left.
		"timeline.*",
		"tasks.*",
		// Akira's consensus severity changes (ADR-029).
		"system.health.consensus",
		// Not ebpf.* / compute.* / traces.{packet,flow,latency}: the eBPF
		// ingestor consumes those (ebpfPkg.Topics) and hands traces.* to the
		// trace view itself (ADR-147 Phase 10). Subscribed here too, each
		// event reached the page a second time as a generic "event".
		"traces.correlated",
	}
}

// loadServiceEndpoints loads service endpoint overrides from a file.
// File format: one "name=host:port" per line. Lines starting with # are comments.
// Also checks SERVICES_FILE env var if no flag provided.
// Returns nil map (no overrides) if no file specified.
func loadServiceEndpoints(path string) (map[string]string, error) {
	if path == "" {
		path = os.Getenv("SERVICES_FILE")
	}
	if path == "" {
		return nil, nil
	}

	// path is the configured SERVICES_FILE env var — operator-controlled.
	f, err := os.Open(path) // #nosec G703,G304 -- operator-controlled config path
	if err != nil {
		return nil, fmt.Errorf("open services file: %w", err)
	}
	defer f.Close()

	endpoints, err := health.ParseServiceEndpoints(f)
	if err != nil {
		return nil, err
	}
	return endpoints, nil
}
