// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

// Command wotan is Wotan, the Kingdom's message bus: topic publish and
// subscribe over gRPC and HTTP, rooms and members, a ring buffer per room,
// signed config topics, an allow-list per service (configs/wotan.yaml) and
// optional active-passive clustering. See wiki/Service-Wotan.md.
package main

import (
	"context"
	"crypto/tls"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"strconv"
	"syscall"
	"time"

	"github.com/rs/zerolog/log"
	"golang.org/x/time/rate"
	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/keepalive"

	"unheaded/pkg/auth"
	"unheaded/pkg/cmdline"
	"unheaded/pkg/grpcstop"
	"unheaded/pkg/httputil"
	klog "unheaded/pkg/logger"
	"unheaded/pkg/metrics/prom"
	pqtls "unheaded/pkg/tls"
	"unheaded/services/wotan/internal/api"
	"unheaded/services/wotan/internal/cluster"
	grpcservice "unheaded/services/wotan/internal/grpc"
	"unheaded/services/wotan/internal/logger"
	"unheaded/services/wotan/internal/member"
	"unheaded/services/wotan/internal/metrics"
	"unheaded/services/wotan/internal/middleware"
	"unheaded/services/wotan/internal/room"
	"unheaded/services/wotan/internal/signing"
	"unheaded/services/wotan/internal/store"
	"unheaded/services/wotan/internal/wotan"
	chatpb "unheaded/services/wotan/proto"
)

var (
	// Version is set during build
	Version = "dev"
)

// Config holds server configuration
type Config struct {
	// Server
	BufferSize  int
	BufferBytes int
	BufferTotal int
	MaxRooms    int
	RoomQuota   int
	MaxMembers  int
	// BindAddr is the address both listeners bind; "" means every interface.
	BindAddr     string
	HTTPPort     int
	GRPCPort     int
	AdminEnabled bool

	// TLS
	EnableTLS   bool
	TLSCertFile string
	TLSKeyFile  string
	// The gRPC listener's own pair (ADR-159: a mesh, ML-DSA-87 certificate).
	// Empty: see grpcCertFiles.
	GRPCTLSCertFile string
	GRPCTLSKeyFile  string

	// Logging
	LogLevel  string
	LogPretty bool

	// Rate limiting
	RateLimit   float64
	RateBurst   int
	RateCleanup time.Duration

	// Timeouts
	ReadTimeout            time.Duration
	WriteTimeout           time.Duration
	IdleTimeout            time.Duration
	PendingApprovalTimeout time.Duration
	ShutdownTimeout        time.Duration

	// Topic config
	TopicConfigPath string

	// CORS
	CORSOrigins []string

	// Cluster
	ClusterMode            string
	ClusterRole            string
	ClusterNodeID          string
	ClusterPeerAddr        string
	ClusterReplicationPort int
	ClusterPKIDir          string
	StoreType              string
	StoreDataDir           string
}

func main() {
	// Parse command line flags using the global FlagSet (real-binary path).
	// Tests construct their own FlagSet via parseFlagsFromSet so they
	// don't pollute global state.
	config := parseFlags(flag.CommandLine, os.Args[1:])

	// Profiling: off unless PPROF_ADDR names a loopback address (S-LOW-FRUIT
	// Phase 4; same switch as dashboard-backend).
	if addr := os.Getenv("PPROF_ADDR"); addr != "" {
		if err := httputil.StartPprof(addr); err != nil {
			fmt.Fprintf(os.Stderr, "wotan: %v\n", err)
			os.Exit(2)
		}
	}

	// Initialize structured logging
	logger.Initialize(logger.Config{
		Level:      klog.MustStart("wotan", klog.Older{Name: "--log-level", Value: config.LogLevel}).String(),
		Pretty:     config.LogPretty,
		WithCaller: false,
	})

	log.Info().
		Str("version", Version).
		Str("go_version", runtime.Version()).
		Msg("starting_unheaded_chat_server")

	log.Info().
		Int("buffer_size", config.BufferSize).
		Int("buffer_bytes", config.BufferBytes).
		Int("buffer_bytes_total", config.BufferTotal).
		Int("http_port", config.HTTPPort).
		Int("grpc_port", config.GRPCPort).
		Bool("tls_enabled", config.EnableTLS).
		Float64("rate_limit", config.RateLimit).
		Int("rate_burst", config.RateBurst).
		Dur("pending_approval_timeout", config.PendingApprovalTimeout).
		Msg("server_configuration")

	// Initialize Prometheus metrics
	m := metrics.Initialize("unheaded_chat")

	// Background-task context. Canceled in the shutdown sequence so
	// every periodic-ticker goroutine observes Done() and returns
	// cleanly within the shutdown deadline (not after it).
	runCtx, runCancel := context.WithCancel(context.Background())

	messageWotan := wotan.NewWotan()

	// Persistent store: memory (msgStore == nil, the room ring buffers) is
	// the default; wal is an explicit opt-in, so a wal store that cannot
	// open, or an unknown store type, refuses to start rather than running
	// memory-only behind a warning.
	//
	// The signed messages in it that are still inside the clock window are
	// kept for the signing policy below: they were accepted, and a restart
	// must not let one in again.
	var accepted []*store.Message
	msgStore, err := openMessageStore(config.StoreType, config.StoreDataDir, config.BufferSize, func(m *store.Message) {
		if m.Signed != nil && time.Since(time.UnixMilli(m.Signed.SignedAtUnixMs)) <= signing.MaxSkew {
			accepted = append(accepted, m)
		}
	})
	if err != nil {
		log.Fatal().Err(err).Str("type", config.StoreType).Str("data_dir", config.StoreDataDir).
			Msg("persistent store failed to open; refusing to start")
	}
	ready := &busReady{admin: config.AdminEnabled}
	if msgStore != nil {
		log.Info().Str("type", config.StoreType).Str("data_dir", config.StoreDataDir).Msg("persistent store initialized")
		ready.store = &watchedStore{MessageStore: msgStore}
		msgStore = ready.store
	}

	// Cluster mode: fail-fast if the operator passed cluster flags. The
	// cluster.Config validation logic exists, but the actual replication
	// wiring isn't complete yet — silently running standalone after
	// "cluster mode enabled" was logged would mislead operators. Refuse
	// to start until cluster wiring lands.
	clusterCfg := cluster.Config{
		Mode:            cluster.Mode(config.ClusterMode),
		Role:            cluster.Role(config.ClusterRole),
		NodeID:          config.ClusterNodeID,
		PeerAddr:        config.ClusterPeerAddr,
		ReplicationPort: config.ClusterReplicationPort,
		PKIDir:          config.ClusterPKIDir,
	}
	if clusterCfg.IsCluster() {
		if err := clusterCfg.Validate(); err != nil {
			log.Fatal().Err(err).Msg("invalid cluster configuration")
		}
		log.Fatal().
			Str("mode", string(clusterCfg.Mode)).
			Str("role", string(clusterCfg.Role)).
			Str("peer", clusterCfg.PeerAddr).
			Msg("cluster mode is not yet implemented in this binary; refusing to start. Drop --cluster-* flags to run standalone.")
	}

	// Load topic configuration (auto-approval allowlist)
	topicConfigPath := os.Getenv("WOTAN_TOPIC_CONFIG")
	if topicConfigPath == "" {
		topicConfigPath = config.TopicConfigPath
	}
	topicCfg, err := api.LoadTopicConfig(topicConfigPath)
	if err != nil {
		log.Fatal().Err(err).Str("path", topicConfigPath).Msg("failed to load topic config")
	}
	log.Info().
		Str("config_path", topicConfigPath).
		Int("auto_approve_count", len(topicCfg.Topics.AutoApprove)).
		Msg("loaded_topic_config")
	if len(topicCfg.Topics.AutoApprove) == 0 {
		// A missing file loads as deny-all. East ran this way for weeks
		// (2026-10-20): every service's publishes refused, nothing said why.
		log.Warn().Str("config_path", topicConfigPath).
			Msg("topic_config_allowlist_empty: no publisher or subscriber will be auto-approved")
	}
	// SIGHUP reloads the allowlists (S-TRUE-WIRE Step 155). Registered
	// here, before any server starts: an unhandled SIGHUP ends the process.
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	go reloadTopicConfigOnHUP(runCtx, hup, topicCfg, topicConfigPath)

	roomManager, memberManager := newManagers(config, topicCfg.RequiresSignature)
	go collectSystemMetrics(runCtx, m, roomManager, memberManager)
	go enforceBufferTotal(runCtx, m, roomManager)
	log.Info().Msg("initialized_core_managers")

	// Create API server
	apiServer := api.NewServer(roomManager, memberManager, messageWotan, config.PendingApprovalTimeout)
	apiServer.TopicConfig = topicCfg
	ready.topics = topicCfg
	apiServer.Store = msgStore // Wire persistent store (nil = memory-only)
	if err := configureAdmin(apiServer, config.AdminEnabled); err != nil {
		log.Fatal().Err(err).Msg("admin endpoints")
	}

	// Setup rate limiter
	rateLimiter := middleware.NewRateLimiter(
		rate.Limit(config.RateLimit),
		config.RateBurst,
		config.RateCleanup,
	)

	log.Info().Msg("initialized_rate_limiter")

	// Setup HTTP server with REST API and middleware chain
	httpMux := setupHTTPRoutes(apiServer, ready, m)
	authCfg := auth.LoadServiceAuthConfig("wotan")
	httpHandler := setupMiddleware(httpMux, rateLimiter, config.CORSOrigins, authCfg.Proxies)

	// Service auth (AUTH_ENABLED=true, ADR-103 §6): every HTTP request and
	// gRPC call carries a service token from a caller in AUTH_ALLOW_CALLERS;
	// auto-approve keys on the token's verified subject. A bad auth
	// configuration refuses to start rather than serve open.
	// --enable-tls and its files are this program's own; who must show a
	// certificate is UNHEADED_TLS_MTLS_ENABLED and UNHEADED_TLS_CLIENT_NAMES,
	// checked against UNHEADED_TLS_CA_CERT, as at every service.
	var callers *pqtls.ClientCerts
	if config.EnableTLS {
		if callers, err = pqtls.ListenerClientCerts("wotan"); err != nil {
			log.Fatal().Err(err).Msg("TLS client certificates")
		}
		authCfg.ClientCerts = callers
	}
	srvHandler, grpcAuthOpts, err := wotanAuth(httpHandler, authCfg)
	if err != nil {
		log.Fatal().Err(err).Msg("auth configuration unusable (ADR-103)")
	}
	apiServer.RequireIdentity = authCfg.Enabled
	ready.identity = authCfg.Enabled
	srvHandler = httputil.SecurityHeaders(httputil.NewServiceMetrics("wotan").Instrument(httpMux, srvHandler))

	httpServer := &http.Server{
		Addr:              listenAddr(config.BindAddr, config.HTTPPort),
		Handler:           srvHandler,
		ReadTimeout:       config.ReadTimeout,
		ReadHeaderTimeout: 5 * time.Second, // slowloris defense — header phase tighter than body
		WriteTimeout:      config.WriteTimeout,
		IdleTimeout:       config.IdleTimeout,
		MaxHeaderBytes:    1 << 20, // 1 MB
	}

	// Configure TLS if enabled.
	if config.EnableTLS {
		if config.TLSCertFile == "" || config.TLSKeyFile == "" {
			log.Fatal().Msg("TLS enabled but cert/key files not provided")
		}

		// The certificate goes into the config: pkg/tls makes the listener
		// (ADR-159: the Browser profile, a 1024 group for a client that can).
		cert, err := tls.LoadX509KeyPair(config.TLSCertFile, config.TLSKeyFile)
		if err != nil {
			log.Fatal().Err(err).Msg("TLS certificate")
		}
		httpServer.TLSConfig = httpTLSConfig(cert, callers)
	}

	// Start HTTP server
	go func() {
		log.Info().
			Int("port", config.HTTPPort).
			Bool("tls", config.EnableTLS).
			Msg("starting_http_server")

		var err error
		if config.EnableTLS {
			err = pqtls.ListenAndServe(httpServer)
		} else {
			err = httpServer.ListenAndServe()
		}
		if err != nil && err != http.ErrServerClosed {
			log.Fatal().Err(err).Msg("http_server_error")
		}
	}()

	// Create and start gRPC streaming services
	chatService := grpcservice.NewChatService(roomManager, memberManager, messageWotan)
	chatService.Permissions = topicCfg // FND-043: a topic's room is its name

	// Create TopicStream gRPC service - THE COSMIC WHEEL
	signingKeys, err := topicCfg.TrustedSigningKeys()
	if err != nil {
		log.Fatal().Err(err).Str("path", topicConfigPath).Msg("topic_config_signing_keys_invalid")
	}
	log.Info().Int("trusted_signing_keys", len(signingKeys)).Msg("config.* publishes need a signature from one of these keys")
	topicService := grpcservice.NewTopicService(roomManager, memberManager, messageWotan, signingKeys...)
	// drift.* (and any topics.signed_prefixes entry) is signed by its own
	// keys only (ADR-105); with none configured, drift.* is closed.
	signingPolicy, err := topicCfg.SigningPolicy()
	if err != nil {
		log.Fatal().Err(err).Str("path", topicConfigPath).Msg("topic_config_signed_prefixes_invalid")
	}
	for _, m := range accepted {
		signingPolicy.Remember(m.RoomID, signing.Signed{Signature: m.Signed.Signature, SignedAtUnixMs: m.Signed.SignedAtUnixMs})
	}
	if msgStore != nil {
		log.Info().Int("signatures", len(accepted)).Msg("accepted signatures read back from the message log")
	}
	topicService.SetSigningPolicy(signingPolicy)
	log.Info().Int("signed_prefixes", len(topicCfg.Topics.SignedPrefixes)).Msg("config.* and drift.* take only signed publishes")
	// Same allowlist the HTTP path applies, so a publisher cannot dodge the
	// approval gate simply by using gRPC (configs/wotan.yaml topics.auto_approve).
	topicService.AutoApprove = topicCfg
	topicService.Permissions = topicCfg // FND-043: per-identity topic lists, same file
	topicService.Store = msgStore       // gRPC publishes persist like HTTP ones (nil = memory-only)
	topicService.RequireIdentity = authCfg.Enabled

	// gRPC server hardening (CLAUDE.md baseline). Without these, a
	// client can DoS the server via giant messages, abusive keepalive
	// pings, or by holding idle connections forever.
	grpcOpts := []grpc.ServerOption{
		// One cap both ways: PublishTopic refuses a message whose event
		// would not fit it on the way out.
		grpc.MaxRecvMsgSize(grpcservice.MaxMessageBytes),
		grpc.MaxSendMsgSize(grpcservice.MaxMessageBytes),
		grpc.KeepaliveParams(keepalive.ServerParameters{
			MaxConnectionIdle: 5 * time.Minute,  // close idle conns
			Time:              30 * time.Second, // server pings clients this often
			Timeout:           10 * time.Second, // ping ack deadline
		}),
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{
			MinTime:             10 * time.Second, // reject clients pinging more often
			PermitWithoutStream: true,             // allow keepalive on idle streams
		}),
	}

	grpcOpts = append(grpcOpts, grpcAuthOpts...)
	grpcOpts = append(grpcOpts, endStreamsWith(runCtx))

	var grpcServer *grpc.Server
	if config.EnableTLS {
		certFile, keyFile, mesh := grpcCertFiles(config.TLSCertFile, config.TLSKeyFile, config.GRPCTLSCertFile, config.GRPCTLSKeyFile)
		cert, err := tls.LoadX509KeyPair(certFile, keyFile)
		if err != nil {
			log.Fatal().Err(err).Str("cert", certFile).Msg("failed_to_load_tls_credentials")
		}
		log.Info().Str("cert", certFile).Bool("mesh_pair_beside_http", mesh).Msg("grpc_tls_certificate")
		// Strict (ADR-159): TLS 1.3, the ML-KEM-1024 groups, AES-256.
		grpcOpts = append(grpcOpts, grpc.Creds(pqtls.ServerTLSConfigToCredentials(grpcTLSConfig(cert, callers))))
	}
	grpcServer = grpc.NewServer(grpcOpts...)

	// Register gRPC service implementations
	chatpb.RegisterChatStreamServer(grpcServer, chatService)
	chatpb.RegisterTopicStreamServer(grpcServer, topicService)

	// Register gRPC health service (grpc.health.v1)
	healthServer := health.NewServer()
	healthpb.RegisterHealthServer(grpcServer, healthServer)
	healthServer.SetServingStatus("wotan", healthpb.HealthCheckResponse_SERVING)

	go func() {
		lis, err := net.Listen("tcp", listenAddr(config.BindAddr, config.GRPCPort))
		if err != nil {
			log.Fatal().Err(err).Msg("failed_to_listen_grpc_port")
		}

		log.Info().
			Int("port", config.GRPCPort).
			Bool("tls", config.EnableTLS).
			Msg("starting_grpc_server (ChatStream + TopicStream)")

		ready.grpc.Store(true)
		if err := grpcServer.Serve(lis); err != nil {
			log.Fatal().Err(err).Msg("grpc_server_error")
		}
	}()

	// Pending-member monitor (10s tick logger; previously misnamed
	// `startAdminCLI` — it doesn't start a CLI, it just logs).
	if config.AdminEnabled {
		go monitorPendingMembers(runCtx, memberManager, roomManager)
	}

	// Start periodic cleanup of expired pending members
	go cleanupExpiredMembers(runCtx, memberManager)

	// Wait for shutdown signal
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	<-stop

	log.Info().Msg("shutdown_signal_received")
	ready.draining.Store(true)

	// Cancel the background-task context first so ticker goroutines
	// observe Done() and exit cleanly. Without this they ride past the
	// shutdown deadline and the daemon takes the full timeout to stop
	// even when there's nothing to drain.
	runCancel()

	// Graceful shutdown — deadline configurable via --shutdown-timeout.
	ctx, cancel := context.WithTimeout(context.Background(), config.ShutdownTimeout)
	defer cancel()

	log.Info().Msg("draining_grpc_connections")
	if !grpcstop.Within(ctx, grpcServer) {
		log.Warn().Dur("shutdown_timeout", config.ShutdownTimeout).Msg("grpc_calls_ended_at_the_shutdown_deadline")
	}

	log.Info().Msg("shutting_down_http_server")
	if err := httpServer.Shutdown(ctx); err != nil {
		log.Error().Err(err).Msg("http_server_shutdown_error")
	}

	log.Info().Msg("closing_message_wotan")
	messageWotan.Close()

	if msgStore != nil {
		log.Info().Msg("closing_persistent_store")
		if err := msgStore.Close(); err != nil {
			log.Error().Err(err).Msg("persistent_store_close_error")
		}
	}

	log.Info().Msg("server_stopped_gracefully")
}

// newManagers makes the rooms and the members with the bounds the flags set.
// signed says which topics take only signed messages: the topic file's list,
// the one publishes are held to. Those are evicted from last.
func newManagers(config Config, signed func(topic string) bool) (*room.Manager, *member.Manager) {
	rooms := room.NewManager(config.BufferSize)
	rooms.SetBufferBytes(config.BufferBytes)
	rooms.SetTotalBytes(config.BufferTotal)
	rooms.SetMaxRooms(config.MaxRooms)
	rooms.SetRoomQuota(config.RoomQuota)
	rooms.SetKeep(signed)
	members := member.NewManager()
	members.SetMaxMembers(config.MaxMembers)
	return rooms, members
}

// openMessageStore opens the message store --store-type names. Memory ("" or
// "memory") returns (nil, nil): the room ring buffers are the store, and
// apiServer.Store / topicService.Store take nil as memory-only. Any other
// type goes through store.New, and its error is returned for main to refuse
// startup: persistence is an explicit opt-in (ADR-005), so a failure must
// not degrade to memory silently, and an unknown type (postgres and hybrid
// were removed 2026-11-09) is a configuration mistake. readBack gets every
// message the store holds already.
func openMessageStore(storeType, dataDir string, capacity int, readBack func(*store.Message)) (store.MessageStore, error) {
	if storeType == "" || storeType == string(store.MemoryStoreType) {
		return nil, nil
	}
	s, err := store.New(store.Config{
		Type:     store.StoreType(storeType),
		Capacity: capacity,
		DataDir:  dataDir,
		SyncMode: "batch",
		ReadBack: readBack,
	})
	if err != nil {
		return nil, fmt.Errorf("open %s store: %w", storeType, err)
	}
	return s, nil
}

// listenAddr joins a bind address and a port; an empty address means every
// interface, and an IPv6 literal gets brackets.
func listenAddr(bind string, port int) string {
	return net.JoinHostPort(bind, strconv.Itoa(port))
}

// defaultRoomQuota is -room-quota: 10000 rooms over the 23 identities on
// configs/wotan.yaml's auto_approve is 434 each, and 400 leaves every one of
// them its whole share at once with the cap unreached. The busiest real caller
// names a few dozen topics (logs.<service>.<level>, metrics.<service>).
const defaultRoomQuota = 400

var wotanSpec = cmdline.Spec{
	Name:    "wotan",
	Purpose: "Wotan: the Kingdom's message bus, topic pub/sub over gRPC and HTTP.",
}

// parseFlags binds the wotan flag schema to fs and parses args. Pass
// flag.CommandLine + os.Args[1:] from main() for the production path;
// tests pass their own *flag.FlagSet so they don't pollute global state
// and can exercise multiple flag combinations within one test process.
func parseFlags(fs *flag.FlagSet, args []string) Config {
	config := Config{}

	// Server flags
	fs.IntVar(&config.BufferSize, "buffer-size", 10000, "Ring buffer size per room")
	fs.IntVar(&config.BufferBytes, "buffer-bytes", 8<<20, "Payload byte budget per room; oldest messages are dropped past it (0 = none)")
	fs.IntVar(&config.MaxMembers, "max-members", 100000, "Most members (subscribers and publishers) that may exist at once; past it new subscribes and new publishers are refused (0 = none). Approved members are never reaped")
	fs.IntVar(&config.MaxRooms, "max-rooms", 10000, "Most rooms (topics) that may exist; publishing to a new topic past it is refused (0 = none). Rooms are never reaped, and any auto-approved publisher mints one by naming a topic")
	fs.IntVar(&config.RoomQuota, "room-quota", defaultRoomQuota, "Most rooms one verified caller may make; past it that caller's new topics are refused and rooms it already has stay open (0 = none). Rooms are never reaped, so without it one caller could spend all of -max-rooms")
	fs.IntVar(&config.BufferTotal, "buffer-bytes-total", 64<<20, "Budget for every room together, content plus per-message overhead; the oldest messages of the largest rooms are dropped past it, those of signed topics last (0 = none)")
	fs.StringVar(&config.BindAddr, "bind", "", "address the HTTP and gRPC listeners bind (default: every interface)")
	fs.IntVar(&config.HTTPPort, "http-port", 18000, "HTTP REST API port")
	fs.IntVar(&config.GRPCPort, "grpc-port", 18001, "gRPC streaming port")
	fs.BoolVar(&config.AdminEnabled, "admin", false, "Enable admin endpoints (/api/v1/admin/*); requires "+adminKeyEnv+" in the environment")

	// TLS flags
	fs.BoolVar(&config.EnableTLS, "enable-tls", false, "Enable TLS 1.3")
	fs.StringVar(&config.TLSCertFile, "tls-cert", "", "TLS certificate file")
	fs.StringVar(&config.TLSKeyFile, "tls-key", "", "TLS key file")
	fs.StringVar(&config.GRPCTLSCertFile, "grpc-tls-cert", "", "the gRPC listener's certificate (default: <tls-cert>'s -mesh.pem twin if present, else --tls-cert)")
	fs.StringVar(&config.GRPCTLSKeyFile, "grpc-tls-key", "", "the gRPC listener's key (default: the -mesh-key.pem twin if present, else --tls-key)")

	// Logging flags
	fs.StringVar(&config.LogLevel, "log-level", "", "older name of LOG_LEVEL: debug, info, warn, error")
	fs.BoolVar(&config.LogPretty, "log-pretty", false, "Pretty print logs for development")

	// Rate limiting flags
	fs.Float64Var(&config.RateLimit, "rate-limit", 100.0, "Rate limit (requests per second)")
	fs.IntVar(&config.RateBurst, "rate-burst", 200, "Rate limit burst size")
	config.RateCleanup = 5 * time.Minute

	// Timeout flags — promoted from hardcoded constants so operators
	// can tune for slow streams without recompiling.
	fs.DurationVar(&config.ReadTimeout, "read-timeout", 15*time.Second, "HTTP server ReadTimeout (full request including body)")
	fs.DurationVar(&config.WriteTimeout, "write-timeout", 15*time.Second, "HTTP server WriteTimeout")
	fs.DurationVar(&config.IdleTimeout, "idle-timeout", 60*time.Second, "HTTP server IdleTimeout (keep-alive)")
	fs.DurationVar(&config.ShutdownTimeout, "shutdown-timeout", 15*time.Second, "graceful shutdown deadline")
	fs.DurationVar(&config.PendingApprovalTimeout, "pending-approval-timeout", 1*time.Hour, "Timeout for pending member approval requests")

	// Topic config flag
	fs.StringVar(&config.TopicConfigPath, "topic-config", "configs/wotan.yaml", "Path to topic configuration file (auto-approval allowlist)")

	// CORS flags
	config.CORSOrigins = []string{"*"} // Configure as needed

	// Cluster flags (Wave 9 — The Twin Ravens)
	fs.StringVar(&config.ClusterMode, "cluster-mode", "standalone", "Cluster mode (standalone|cluster)")
	fs.StringVar(&config.ClusterRole, "cluster-role", "primary", "Cluster role (primary|standby)")
	fs.StringVar(&config.ClusterNodeID, "cluster-node-id", "", "Node identifier (default: hostname)")
	fs.StringVar(&config.ClusterPeerAddr, "cluster-peer", "", "Peer node address (host:port)")
	fs.IntVar(&config.ClusterReplicationPort, "cluster-replication-port", 18002, "Replication gRPC port")
	fs.StringVar(&config.ClusterPKIDir, "cluster-pki-dir", "/var/lib/unheaded/pki", "PKI directory for mTLS")

	// Store flags
	fs.StringVar(&config.StoreType, "store-type", "memory", "Message store: memory (default, in-memory ring buffers) or wal (opt-in write-ahead log on disk; startup fails if it cannot open)")
	fs.StringVar(&config.StoreDataDir, "store-data-dir", "/var/lib/unheaded/wotan/data", "Directory for the wal store")

	// ADR-111: --help, --version and a usage error go through cmdline.
	// Only the real binary exits; a test's FlagSet gets the config back.
	if code, exit := cmdline.ParseSet(fs, wotanSpec, args, os.Stdout, os.Stderr); exit && fs == flag.CommandLine {
		os.Exit(code)
	}
	return config
}

// wotanAuth wraps Wotan's HTTP handler with service auth and returns the
// gRPC server options that do the same for every call (grpc.health.v1
// exempt). With auth off it returns h and no options. Every route but
// /health, /ready and /metrics needs a token, reads included: topics carry
// every service's logs and health reports. RBAC: writes need a service
// (or operator/admin) identity; /api/v1/admin/* needs admin on top of the
// admin key.
func wotanAuth(h http.Handler, cfg auth.ServiceAuthConfig) (http.Handler, []grpc.ServerOption, error) {
	if !cfg.Enabled {
		log.Warn().Msg("AUTH_ENABLED is off: Wotan takes calls from anyone, and auto-approve trusts self-reported display names (ADR-103 §6)")
		return h, nil, nil
	}
	a, err := auth.NewServiceAuthenticator(cfg)
	if err != nil {
		return nil, nil, err
	}
	wrapped, err := auth.NewServiceHandler(h, cfg, auth.ServiceRoutes{})
	if err != nil {
		return nil, nil, err
	}
	log.Info().Strs("allow_callers", cfg.AllowCallers).Msg("service auth on: HTTP and gRPC need a service token (aud=wotan)")
	return wrapped, grpcservice.AuthServerOptions(a), nil
}

// setupHTTPRoutes configures HTTP endpoints
func setupHTTPRoutes(s *api.Server, ready *busReady, m *metrics.Metrics) *http.ServeMux {
	mux := http.NewServeMux()

	// Observability endpoints (no rate limiting)
	mux.Handle("/metrics", prom.Handler())
	mux.HandleFunc("/health", httputil.ProbeMethods(s.Health))
	mux.HandleFunc("/ready", httputil.ProbeMethods(ready.handler))

	// Topic pub/sub endpoints (Fae Chamber message bus)
	mux.HandleFunc("/api/v1/topics/", s.TopicRouter)
	mux.HandleFunc("/api/v1/topics", s.TopicRouter)

	// Room-based API endpoints (legacy chat)
	mux.HandleFunc("/api/v1/join", s.JoinRoom)
	mux.HandleFunc("/api/v1/messages/send", s.SendMessage)
	mux.HandleFunc("/api/v1/messages/delete", s.DeleteMessage)
	mux.HandleFunc("/api/v1/messages", s.GetMessages)

	// Admin endpoints
	if ready.admin {
		mux.HandleFunc("/api/v1/admin/pending", s.GetPendingMembers)
		mux.HandleFunc("/api/v1/admin/approve", s.ApproveMember)
		mux.HandleFunc("/api/v1/admin/approve-all", s.ApproveAllMembers)
		mux.HandleFunc("/api/v1/admin/deny", s.DenyMember)
	}

	return mux
}

// setupMiddleware creates the middleware chain
func setupMiddleware(handler http.Handler, rateLimiter *middleware.RateLimiter, corsOrigins []string, proxies httputil.Proxies) http.Handler {
	return middleware.Chain(handler,
		middleware.Recovery,                                 // Recover from panics
		middleware.Logging(proxies),                         // Structured logging
		middleware.MetricsFor(middleware.MuxRoute(handler)), // Prometheus metrics, path = mux pattern
		middleware.SecurityHeaders,                          // Security headers
		middleware.CORS(corsOrigins),                        // CORS support
		rateLimiter.Middleware,                              // Rate limiting
		middleware.Timeout(30*time.Second),                  // Request timeout
	)
}

// collectSystemMetrics periodically collects system metrics. Returns
// when ctx is canceled (during graceful shutdown).
func collectSystemMetrics(ctx context.Context, m *metrics.Metrics, rooms *room.Manager, members *member.Manager) {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()

	var mem runtime.MemStats
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			runtime.ReadMemStats(&mem)
			m.GoroutinesActive.Set(float64(runtime.NumGoroutine()))
			m.MemoryAllocated.Set(float64(mem.Alloc))
			for _, rm := range rooms.List() {
				m.UpdateRoomBufferMetrics(rm.ID, rm.Buffer.Size(), rm.Buffer.Count(), rm.Buffer.Bytes())
			}
			updateCountGauges(m, rooms, members)
		}
	}
}

// updateCountGauges sets rooms_total, members_approved and members_pending.
// They were registered and never set: they read 0 while one member per
// publish piled up for good (bfdb194f).
func updateCountGauges(m *metrics.Metrics, rooms *room.Manager, members *member.Manager) {
	m.RoomsTotal.Set(float64(rooms.Count()))
	if members != nil {
		m.MembersApproved.Set(float64(members.CountByStatus(member.StatusApproved)))
		m.MembersPending.Set(float64(members.CountByStatus(member.StatusPending)))
	}
}

// signedEvictedLogEvery is the pause between two log lines about messages lost
// from signed topics; the counter has them all.
const signedEvictedLogEvery = time.Minute

// enforceBufferTotal keeps every room together within --buffer-bytes-total.
// Per-room budgets alone did not bound Wotan: it was OOM-killed in its 256
// MiB container (2026-10-18) and, reproduced locally, ~50 log topics of
// 10,000 small messages each held 290 MiB of heap while every room was
// within its own budget. Every 250 ms: between ticks Wotan can overshoot
// by what arrives in that time, a few hundred KB at observed rates.
func enforceBufferTotal(ctx context.Context, m *metrics.Metrics, rooms *room.Manager) {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	var warned time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			u := rooms.EnforceTotal()
			m.RoomBuffersFootprint.Set(float64(u.Total))
			m.RoomBuffersSigned.Set(float64(u.Kept))
			if n := u.Dropped + u.KeptDropped; n > 0 {
				m.RoomBufferEvicted.Add(float64(n))
			}
			if u.KeptDropped > 0 {
				m.RoomBufferSignedLost.Add(float64(u.KeptDropped))
				if time.Since(warned) >= signedEvictedLogEvery {
					warned = time.Now()
					log.Error().Strs("topics", u.KeptRooms).Int("dropped", u.KeptDropped).Int("signed_bytes", u.Kept).
						Msg("signed_topics_evicted: they alone are over --buffer-bytes-total")
				}
			}
		}
	}
}

// monitorPendingMembers logs pending member requests every 10 s. Was
// previously named `startAdminCLI`, which was a misnomer — there is no
// CLI here, just a periodic log loop. Approval/denial happens via the
// HTTP API endpoints registered in setupHTTPRoutes. Returns when ctx
// is canceled.
func monitorPendingMembers(ctx context.Context, memberMgr *member.Manager, roomMgr *room.Manager) {
	log.Info().Msg("pending_member_monitor_started")
	log.Info().Msg("use_http_api_endpoints_to_approve_deny_members")

	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			pending := memberMgr.GetAllPending()
			if len(pending) > 0 {
				for _, m := range pending {
					log.Info().
						Str("member_id", m.ID.String()).
						Str("member_name", m.Name).
						Str("room_id", m.RoomID).
						Time("requested_at", m.RequestedAt).
						Msg("pending_member_request")
				}
			}
		}
	}
}

// cleanupExpiredMembers periodically removes expired pending member
// requests. Returns when ctx is canceled.
func cleanupExpiredMembers(ctx context.Context, memberMgr *member.Manager) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			expiredCount := memberMgr.CleanupExpiredPending()
			if expiredCount > 0 {
				log.Info().
					Int("expired_count", expiredCount).
					Msg("cleaned_up_expired_pending_members")
			}
		}
	}
}
