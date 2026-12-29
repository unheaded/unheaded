// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

// Command protocol-api serves the Unheaded Protocol API: Monad encode, decode
// and validate, Sophia dictionary listing, Wotan protocol RAM reads and writes,
// Anamnesis events and flows, over HTTP (/api/v1/...) and gRPC
// (proto/unheaded/v1). --mode=mock answers from in-memory data; --mode=bpf reads
// the maps pinned under --bpf-maps. With an API key set (--api-key-file or
// PROTOCOL_API_KEY) every call must carry it (HTTP header X-API-Key, gRPC
// metadata x-api-key).
package main

import (
	"context"
	"crypto/subtle"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/time/rate"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/rs/zerolog/log"

	"unheaded/pkg/auth"
	"unheaded/pkg/cmdline"
	"unheaded/pkg/grpcstop"
	"unheaded/pkg/httputil"
	"unheaded/pkg/logger"
	"unheaded/pkg/ports"
	pb "unheaded/proto/unheaded/v1"
)

var (
	restPort = ports.DefaultAddr(ports.ProtocolAPIREST)
	grpcPort = ports.DefaultAddr(ports.ProtocolAPIGRPC)
)

const (
	apiKeyHeader = "X-API-Key" // #nosec G101 -- HTTP header NAME, not a key value
	// apiKeyMetadata is apiKeyHeader on gRPC, whose metadata keys are lower case.
	apiKeyMetadata = "x-api-key"        // #nosec G101 -- metadata NAME, not a key value
	apiKeyEnv      = "PROTOCOL_API_KEY" // #nosec G101 -- variable NAME, not a key value
	version        = "0.1.0"
	drainTimeout   = 30 * time.Second
	rateLimitQPS   = 1000
)

var (
	mode        = flag.String("mode", "mock", "Backend mode: mock (in-memory) or bpf (pinned maps)")
	apiKey      = flag.String("api-key", "", "API key for authentication (empty = disabled); prefer --api-key-file or "+apiKeyEnv+", as argv is visible to every local user")
	apiKeyFile  = flag.String("api-key-file", "", "file holding the API key")
	bpfMapsPath = flag.String("bpf-maps", "/sys/fs/bpf/unheaded", "Path to pinned BPF maps")
	logRequests = flag.Bool("log", true, "Enable request logging")
	// Deprecated: use --mode=mock instead. Kept for backwards compatibility.
	mockMode = flag.Bool("mock", false, "Alias for --mode=mock (deprecated)")
)

// Global state
var (
	globalMockMode bool // Derived from globalBackend.Mode(); kept for backwards compat
	globalAPIKey   string
	// globalAudit records the legacy key's decisions (auth.NewServiceAudit).
	globalAudit func(auth.AuditEvent)
	// globalProxies is whom those lines believe about the client.
	globalProxies httputil.Proxies
	// (globalBPFPath was once threaded through to map readers but the
	// modern path goes via globalBackend; the variable was assigned but
	// never read. Removed.)

	// Rate limiters per route pattern (rateLimitMiddleware)
	rateLimiters = make(map[string]*rate.Limiter)
	rlMutex      sync.RWMutex
)

type HealthResponse struct {
	Status  string `json:"status"`
	Mode    string `json:"mode"`
	Version string `json:"version"`
}

func main() {
	cmdline.Parse(cmdline.Spec{
		Name:     "protocol-api",
		Purpose:  "Serve the Unheaded Protocol API over HTTP and gRPC, backed by mock data or pinned BPF maps.",
		Examples: []string{"protocol-api --mode mock", "protocol-api --mode bpf --bpf-maps /sys/fs/bpf/unheaded"},
		Version:  version,
	})

	logger.MustStart("protocol-api")

	// Resolve backend mode: --mock flag (deprecated) overrides --mode.
	resolvedMode := *mode
	if *mockMode {
		resolvedMode = "mock"
	}
	switch resolvedMode {
	case "mock":
		globalBackend = NewMockBackend()
	case "bpf":
		globalBackend = NewBPFBackend(*bpfMapsPath)
	default:
		log.Fatal().Msgf("Unknown --mode %q (valid: mock, bpf)", resolvedMode)
	}
	globalMockMode = IsMockMode()
	key, err := resolveAPIKey(*apiKey, *apiKeyFile, os.Getenv)
	if err != nil {
		log.Fatal().Msgf("API key: %v", err)
	}
	globalAPIKey = key
	_ = bpfMapsPath // path is owned by globalBackend; flag still parsed for CLI compat

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Setup signal handlers
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGTERM, syscall.SIGINT)

	// REST server, with pkg/auth on top of the legacy --api-key check
	// (AUTH_ENABLED=true, ADR-103). A configuration auth cannot use stops
	// the service here rather than serving it open.
	authCfg := auth.LoadServiceAuthConfig("protocol-api")
	for _, w := range startupWarnings(authCfg, key, *apiKey) {
		log.Warn().Msgf("%s", w)
	}
	if globalProxies, err = httputil.ProxiesFromEnv(); err != nil {
		log.Fatal().Msgf("protocol-api: %v", err)
	}
	globalAudit, err = auth.NewServiceAudit(authCfg)
	if err != nil {
		log.Fatal().Msgf("auth: %v (see ADR-103)", err)
	}
	srvHandler, err := newRESTHandler(authCfg)
	if err != nil {
		log.Fatal().Msgf("auth: %v (see ADR-103)", err)
	}
	grpcServer, err := newGRPCServer(authCfg)
	if err != nil {
		log.Fatal().Msgf("auth (gRPC): %v (see ADR-103)", err)
	}

	restServer := &http.Server{
		Addr:           restPort,
		Handler:        srvHandler,
		MaxHeaderBytes: 1 << 20, // 1 MB
		// Timeouts match the service template in pkg/service/service.go.
		// Without ReadHeaderTimeout a client can hold a connection open sending
		// headers a byte at a time (slowloris) until the server exhausts its
		// connection budget. gosec G112.
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	// gRPC server
	grpcListener, err := net.Listen("tcp", grpcPort)
	if err != nil {
		log.Fatal().Msgf("Failed to listen on gRPC port %s: %v", grpcPort, err)
	}

	// Start servers in goroutines
	go func() {
		log.Info().Msgf("Starting REST server on %s (mode: %s)", restPort, modeString())
		if err := restServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatal().Msgf("REST server error: %v", err)
		}
	}()

	go func() {
		log.Info().Msgf("Starting gRPC server on %s (mode: %s)", grpcPort, modeString())
		if err := grpcServer.Serve(grpcListener); err != nil {
			log.Fatal().Msgf("gRPC server error: %v", err)
		}
	}()

	// Wait for signal
	<-sigChan
	log.Info().Msg("Shutting down gracefully...")

	// Drain with timeout
	shutdownCtx, shutdownCancel := context.WithTimeout(ctx, drainTimeout)
	defer shutdownCancel()

	// A stream lasts as long as its client wants it: the drain is bounded.
	if !grpcstop.Within(shutdownCtx, grpcServer) {
		log.Warn().Msgf("gRPC calls were ended after %s", drainTimeout)
	}

	// Shutdown REST server
	if err := restServer.Shutdown(shutdownCtx); err != nil {
		log.Warn().Msgf("REST shutdown error: %v", err)
	}

	log.Info().Msg("Shutdown complete")
}

// newRESTHandler is the REST mux behind the legacy middleware chain, with
// pkg/auth outermost (S-IRON-GATE Phase 6): with auth on, every route but
// /health needs a token from an AUTH_ALLOW_CALLERS caller (unheaded-cli),
// and a write needs a write role. An error means auth is on but unusable.
func newRESTHandler(cfg auth.ServiceAuthConfig) (http.Handler, error) {
	mux := http.NewServeMux()
	registerRestRoutes(mux)
	restHandler := chainMiddleware(mux,
		loggingMiddleware,
		authMiddleware,
		rateLimitMiddleware(mux),
		recoveryMiddleware,
	)
	return auth.NewServiceHandler(restHandler, cfg, auth.ServiceRoutes{})
}

// grpcInterceptors are the gRPC listener's interceptors, unary and stream:
// with auth on, the caller's token in "authorization" metadata is verified
// like a REST bearer token and a write needs a write role, then both apply
// the legacy API key check. An
// error means auth is on but unusable.
func grpcInterceptors(cfg auth.ServiceAuthConfig) (grpc.UnaryServerInterceptor, grpc.StreamServerInterceptor, error) {
	if !cfg.Enabled {
		return grpcAuthInterceptor, grpcStreamAuthInterceptor, nil
	}
	a, err := auth.NewServiceAuthenticator(cfg)
	if err != nil {
		return nil, nil, err
	}
	verify := auth.GRPCUnaryInterceptor(a)
	verifyStream := auth.GRPCStreamInterceptor(a)
	unary := func(ctx context.Context, req interface{}, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (interface{}, error) {
		return verify(ctx, req, info, func(ctx context.Context, req interface{}) (interface{}, error) {
			if err := grpcRole(ctx, info.FullMethod); err != nil {
				return nil, err
			}
			return grpcAuthInterceptor(ctx, req, info, handler)
		})
	}
	stream := func(srv interface{}, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		return verifyStream(srv, ss, info, func(srv interface{}, ss grpc.ServerStream) error {
			return grpcStreamAuthInterceptor(srv, ss, info, handler)
		})
	}
	return unary, stream, nil
}

// grpcReads are the unary calls that change nothing. Any other needs one of
// the roles REST asks of a write (auth.DefaultServicePolicies).
var grpcReads = map[string]bool{
	pb.MonadService_Encode_FullMethodName:    true,
	pb.MonadService_Decode_FullMethodName:    true,
	pb.MonadService_Validate_FullMethodName:  true,
	pb.SophiaService_List_FullMethodName:     true,
	pb.SophiaService_Get_FullMethodName:      true,
	pb.WotanService_Read_FullMethodName:      true,
	pb.AnamnesisService_Query_FullMethodName: true,
	pb.FlowService_List_FullMethodName:       true,
	pb.FlowService_GetState_FullMethodName:   true,
}

func grpcRole(ctx context.Context, fullMethod string) error {
	id := auth.IdentityFromContext(ctx)
	if grpcReads[fullMethod] || id != nil && (id.HasRole(auth.RoleAdmin) || id.HasRole(auth.RoleOperator) || id.HasRole(auth.RoleService)) {
		return nil
	}
	return status.Error(codes.PermissionDenied, "a write needs the admin, operator or service role")
}

// newGRPCServer builds the gRPC server with every service registered behind
// grpcInterceptors, and a recover around them all.
func newGRPCServer(cfg auth.ServiceAuthConfig, opts ...grpc.ServerOption) (*grpc.Server, error) {
	unaryAuth, streamAuth, err := grpcInterceptors(cfg)
	if err != nil {
		return nil, err
	}
	grpcServer := grpc.NewServer(append(opts,
		grpc.ChainUnaryInterceptor(grpcRecoverUnary, unaryAuth),
		grpc.ChainStreamInterceptor(grpcRecoverStream, streamAuth))...)
	pb.RegisterMonadServiceServer(grpcServer, &monadServer{})
	pb.RegisterSophiaServiceServer(grpcServer, getSophiaServer())
	pb.RegisterWotanServiceServer(grpcServer, getWotanServer())
	pb.RegisterAnamnesisServiceServer(grpcServer, getAnamnesisServer())
	pb.RegisterFlowServiceServer(grpcServer, getFlowServer())
	return grpcServer, nil
}

// startupWarnings says what about this configuration an operator should
// change. The all-interfaces default with no credential stays a warning, not
// a refusal, while deployments reach this service off-host with neither.
func startupWarnings(cfg auth.ServiceAuthConfig, key, argvKey string) []string {
	var out []string
	if argvKey != "" {
		out = append(out, "--api-key is visible to every local user in the process list; use --api-key-file or "+apiKeyEnv)
	}
	if key == "" && auth.CheckListen([]string{restPort, grpcPort}, cfg) != nil {
		out = append(out, fmt.Sprintf("serving %s and %s off loopback with no credential: set AUTH_ENABLED=true or an API key", restPort, grpcPort))
	}
	return out
}

// recordKeyDecision is the legacy key's line in the audit trail, which sits
// beside pkg/auth's own. status is what a refusal is answered with, 0 for a
// gRPC call.
func recordKeyDecision(allowed bool, method, endpoint, ip string, from httputil.Addr, status int) {
	if globalAudit == nil {
		return
	}
	e := auth.AuditEvent{EventType: auth.AuditAPIKeySuccess, Result: "allowed", Method: method, Endpoint: endpoint, IP: ip, Client: from.Client, Via: string(from.Via)}
	if !allowed {
		e.EventType, e.Result, e.Reason = auth.AuditAPIKeyFailure, "denied", "invalid or missing API key"
		e.Status = status
	}
	globalAudit(e)
}

// resolveAPIKey finds the legacy API key: --api-key-file, then
// PROTOCOL_API_KEY, then --api-key, which every local user can read in the
// process list. A file that is named but unusable is an error, so a typo
// cannot leave the service with no key.
func resolveAPIKey(flagKey, file string, getenv func(string) string) (string, error) {
	if file != "" {
		raw, err := os.ReadFile(file) // #nosec G304 -- operator-supplied key file path
		if err != nil {
			return "", fmt.Errorf("--api-key-file: %w", err)
		}
		key := strings.TrimSpace(string(raw))
		if key == "" {
			return "", fmt.Errorf("--api-key-file: %s is empty", file)
		}
		return key, nil
	}
	if key := getenv(apiKeyEnv); key != "" {
		return key, nil
	}
	return flagKey, nil
}

// Middleware chain
type Middleware func(http.Handler) http.Handler

func chainMiddleware(handler http.Handler, middlewares ...Middleware) http.Handler {
	// Reverse order to apply in expected sequence
	for i := len(middlewares) - 1; i >= 0; i-- {
		handler = middlewares[i](handler)
	}
	return handler
}

// loggingMiddleware logs all requests
func loggingMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if *logRequests {
			log.Info().Msgf("[%s] %s %q %q", r.RemoteAddr, r.Method, r.URL.Path, r.UserAgent()) // #nosec G706 -- %q escapes the client's path and agent, so one request stays one line
		}
		next.ServeHTTP(w, r)
	})
}

// authMiddleware enforces API key authentication if configured
func authMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Skip auth for health endpoint
		if r.URL.Path == "/health" {
			next.ServeHTTP(w, r)
			return
		}

		if globalAPIKey != "" {
			ok := apiKeyMatches(r.Header.Get(apiKeyHeader))
			recordKeyDecision(ok, r.Method, r.URL.Path, hostOnly(r.RemoteAddr), httputil.ClientAddr(r, globalProxies), http.StatusUnauthorized)
			if !ok {
				writeJSON(w, http.StatusUnauthorized, map[string]interface{}{
					"code":    http.StatusUnauthorized,
					"message": "Invalid or missing API key",
				})
				return
			}
		}

		next.ServeHTTP(w, r)
	})
}

// rateLimitMiddleware enforces a rate limit for each of mux's routes, keyed
// by the route's pattern (httputil.RouteLabel): every path no route serves
// shares the one "unmatched" limiter. A key of the caller's own path made a
// limiter for each path ever asked for, kept for ever (review X-02).
func rateLimitMiddleware(mux *http.ServeMux) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Skip rate limiting for health endpoint
			if r.URL.Path == "/health" {
				next.ServeHTTP(w, r)
				return
			}

			endpoint := httputil.RouteLabel(mux, r)

			rlMutex.Lock()
			limiter, exists := rateLimiters[endpoint]
			if !exists {
				limiter = rate.NewLimiter(rate.Limit(rateLimitQPS), rateLimitQPS)
				rateLimiters[endpoint] = limiter
			}
			rlMutex.Unlock()

			if !limiter.Allow() {
				writeJSON(w, http.StatusTooManyRequests, map[string]interface{}{
					"code":    http.StatusTooManyRequests,
					"message": "Rate limit exceeded",
				})
				return
			}

			next.ServeHTTP(w, r)
		})
	}
}

// recoveryMiddleware catches panics and returns 500
func recoveryMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if err := recover(); err != nil {
				log.Error().Msgf("PANIC: %v", err)
				writeJSON(w, http.StatusInternalServerError, map[string]interface{}{
					"code":    http.StatusInternalServerError,
					"message": "Internal server error",
				})
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// grpcRecoverUnary is recoveryMiddleware for a unary RPC: a handler's panic ends
// that call with Internal, and the process goes on serving.
func grpcRecoverUnary(ctx context.Context, req interface{}, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (resp interface{}, err error) {
	defer func() {
		if r := recover(); r != nil {
			log.Error().Msgf("PANIC: %s: %v", info.FullMethod, r)
			resp, err = nil, status.Error(codes.Internal, "internal server error")
		}
	}()
	return handler(ctx, req)
}

// grpcRecoverStream is grpcRecoverUnary for a stream.
func grpcRecoverStream(srv interface{}, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) (err error) {
	defer func() {
		if r := recover(); r != nil {
			log.Error().Msgf("PANIC: %s: %v", info.FullMethod, r)
			err = status.Error(codes.Internal, "internal server error")
		}
	}()
	return handler(srv, ss)
}

// grpcAuthInterceptor enforces API key authentication for gRPC
func grpcAuthInterceptor(ctx context.Context, req interface{}, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (interface{}, error) {
	if err := checkGRPCAPIKey(ctx); err != nil {
		return nil, err
	}
	return handler(ctx, req)
}

// grpcStreamAuthInterceptor is grpcAuthInterceptor for streams.
func grpcStreamAuthInterceptor(srv interface{}, ss grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
	if err := checkGRPCAPIKey(ss.Context()); err != nil {
		return err
	}
	return handler(srv, ss)
}

// checkGRPCAPIKey wants the configured key, if any, in "x-api-key" metadata.
func checkGRPCAPIKey(ctx context.Context) error {
	if globalAPIKey == "" {
		return nil
	}
	md, _ := metadata.FromIncomingContext(ctx)
	v := md.Get(apiKeyMetadata)
	ok := len(v) == 1 && apiKeyMatches(v[0])
	fullMethod, _ := grpc.Method(ctx)
	var ip string
	if p, found := peer.FromContext(ctx); found && p.Addr != nil {
		ip = hostOnly(p.Addr.String())
	}
	recordKeyDecision(ok, "GRPC", fullMethod, ip, httputil.Addr{Client: ip, Via: httputil.ViaDirect}, 0)
	if !ok {
		return status.Error(codes.Unauthenticated, "invalid or missing API key")
	}
	return nil
}

// hostOnly drops the port from a peer address.
func hostOnly(addr string) string {
	if host, _, err := net.SplitHostPort(addr); err == nil {
		return host
	}
	return addr
}

// apiKeyMatches compares in constant time.
func apiKeyMatches(provided string) bool {
	return subtle.ConstantTimeCompare([]byte(provided), []byte(globalAPIKey)) == 1
}

// registerRestRoutes registers all REST endpoints
func registerRestRoutes(mux *http.ServeMux) {
	// Health check
	mux.HandleFunc("GET /health", handleHealth)

	// Monad endpoints
	mux.HandleFunc("POST /api/v1/monad/encode", handleMonadEncode)
	mux.HandleFunc("POST /api/v1/monad/decode", handleMonadDecode)
	mux.HandleFunc("POST /api/v1/monad/validate", handleMonadValidate)

	// Sophia endpoints
	mux.HandleFunc("GET /api/v1/sophia/dictionaries", handleSophiaList)
	mux.HandleFunc("GET /api/v1/sophia/dictionaries/{id}", handleSophiaGet)

	// Wotan endpoints
	mux.HandleFunc("POST /api/v1/wotan/read", handleWotanRead)
	mux.HandleFunc("POST /api/v1/wotan/write", handleWotanWrite)

	// Anamnesis endpoints
	mux.HandleFunc("GET /api/v1/anamnesis/events", handleAnamnesisQuery)

	// Flow endpoints
	mux.HandleFunc("GET /api/v1/flows", handleFlowList)
	mux.HandleFunc("POST /api/v1/flows/{label}/inject", handleFlowInject)
}

// Handlers

func handleHealth(w http.ResponseWriter, r *http.Request) {
	mode := "bpf"
	if globalMockMode {
		mode = "mock"
	}

	response := HealthResponse{
		Status:  "ok",
		Mode:    mode,
		Version: version,
	}

	writeJSON(w, http.StatusOK, response)
}

func handleMonadEncode(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		FlowLabel     uint32 `json:"flow_label"`
		KingdomMode   string `json:"kingdom_mode"`
		Timestamp     uint64 `json:"timestamp"`
		SourceAddress string `json:"source_address"`
		DestAddress   string `json:"dest_address"`
		SophiaDictID  uint32 `json:"sophia_dict_id"`
		WotanSequence uint32 `json:"wotan_sequence"`
		Reserved1     uint32 `json:"reserved1"`
		Reserved2     uint32 `json:"reserved2"`
	}

	if err := parseJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]interface{}{
			"code":    http.StatusBadRequest,
			"message": "Invalid request: " + err.Error(),
		})
		return
	}

	// Call Monad service
	monadSvc := &monadServer{}
	pbReq := &pb.EncodeRequest{
		FlowLabel:     req.FlowLabel,
		Timestamp:     req.Timestamp,
		SophiaDictId:  req.SophiaDictID,
		WotanSequence: req.WotanSequence,
		Reserved1:     req.Reserved1,
		Reserved2:     req.Reserved2,
	}

	resp, err := monadSvc.Encode(r.Context(), pbReq)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]interface{}{
			"code":    http.StatusInternalServerError,
			"message": err.Error(),
		})
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"data":    resp.Data,
		"crc16":   resp.Crc16,
		"success": resp.Success,
	})
}

func handleMonadDecode(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		Data string `json:"data"`
	}

	if err := parseJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]interface{}{
			"code":    http.StatusBadRequest,
			"message": "Invalid request",
		})
		return
	}

	monadSvc := &monadServer{}
	pbReq := &pb.DecodeRequest{
		Data: []byte(req.Data),
	}

	resp, err := monadSvc.Decode(r.Context(), pbReq)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]interface{}{
			"code":    http.StatusInternalServerError,
			"message": err.Error(),
		})
		return
	}

	writeJSON(w, http.StatusOK, resp)
}

func handleMonadValidate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		Data string `json:"data"`
	}

	if err := parseJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]interface{}{
			"code":    http.StatusBadRequest,
			"message": "Invalid request",
		})
		return
	}

	monadSvc := &monadServer{}
	pbReq := &pb.DecodeRequest{
		Data: []byte(req.Data),
	}

	resp, err := monadSvc.Validate(r.Context(), pbReq)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]interface{}{
			"code":    http.StatusInternalServerError,
			"message": err.Error(),
		})
		return
	}

	writeJSON(w, http.StatusOK, resp)
}

func handleSophiaList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	sophiaSvc := getSophiaServer()
	pbReq := &pb.DictionaryListRequest{
		Limit:  100,
		Offset: 0,
	}

	resp, err := sophiaSvc.List(r.Context(), pbReq)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]interface{}{
			"code":    http.StatusInternalServerError,
			"message": err.Error(),
		})
		return
	}

	writeJSON(w, http.StatusOK, resp)
}

func handleSophiaGet(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	id := r.PathValue("id")
	var dictID uint32
	if _, err := fmt.Sscanf(id, "%d", &dictID); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]interface{}{
			"code":    http.StatusBadRequest,
			"message": "Invalid dictionary ID",
		})
		return
	}

	sophiaSvc := getSophiaServer()
	pbReq := &pb.DictionaryGetRequest{
		DictionaryId: dictID,
	}

	resp, err := sophiaSvc.Get(r.Context(), pbReq)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]interface{}{
			"code":    http.StatusInternalServerError,
			"message": err.Error(),
		})
		return
	}

	if !resp.Found {
		writeJSON(w, http.StatusNotFound, map[string]interface{}{
			"code":    http.StatusNotFound,
			"message": "Dictionary not found",
		})
		return
	}

	writeJSON(w, http.StatusOK, resp)
}

func handleWotanRead(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		FlowLabel uint32 `json:"flow_label"`
	}

	if err := parseJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]interface{}{
			"code":    http.StatusBadRequest,
			"message": "Invalid request",
		})
		return
	}

	wotanSvc := getWotanServer()
	pbReq := &pb.ReadRequest{
		FlowLabel: req.FlowLabel,
	}

	resp, err := wotanSvc.Read(r.Context(), pbReq)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]interface{}{
			"code":    http.StatusInternalServerError,
			"message": err.Error(),
		})
		return
	}

	writeJSON(w, http.StatusOK, resp)
}

func handleWotanWrite(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		FlowLabel      uint32 `json:"flow_label"`
		StateData      string `json:"state_data"`
		SequenceNumber uint64 `json:"sequence_number"`
	}

	if err := parseJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]interface{}{
			"code":    http.StatusBadRequest,
			"message": "Invalid request",
		})
		return
	}

	wotanSvc := getWotanServer()
	pbReq := &pb.WriteRequest{
		FlowLabel:      req.FlowLabel,
		StateData:      []byte(req.StateData),
		SequenceNumber: req.SequenceNumber,
	}

	resp, err := wotanSvc.Write(r.Context(), pbReq)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]interface{}{
			"code":    http.StatusInternalServerError,
			"message": err.Error(),
		})
		return
	}

	writeJSON(w, http.StatusOK, resp)
}

func handleAnamnesisQuery(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	amnesisSvc := getAnamnesisServer()
	pbReq := &pb.EventQuery{
		Limit: 100,
	}

	resp, err := amnesisSvc.Query(r.Context(), pbReq)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]interface{}{
			"code":    http.StatusInternalServerError,
			"message": err.Error(),
		})
		return
	}

	writeJSON(w, http.StatusOK, resp)
}

func handleFlowList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	flowSvc := getFlowServer()
	pbReq := &emptypb.Empty{}

	resp, err := flowSvc.List(r.Context(), pbReq)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]interface{}{
			"code":    http.StatusInternalServerError,
			"message": err.Error(),
		})
		return
	}

	writeJSON(w, http.StatusOK, resp)
}

func handleFlowInject(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	label := r.PathValue("label")
	var flowLabel uint32
	if _, err := fmt.Sscanf(label, "%d", &flowLabel); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]interface{}{
			"code":    http.StatusBadRequest,
			"message": "Invalid flow label",
		})
		return
	}

	var req struct {
		Payload      string `json:"payload"`
		KingdomMode  string `json:"kingdom_mode"`
		SophiaDictID uint32 `json:"sophia_dict_id"`
	}

	if err := parseJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]interface{}{
			"code":    http.StatusBadRequest,
			"message": "Invalid request",
		})
		return
	}

	flowSvc := getFlowServer()
	pbReq := &pb.InjectRequest{
		FlowLabel:    flowLabel,
		Payload:      []byte(req.Payload),
		SophiaDictId: req.SophiaDictID,
	}

	resp, err := flowSvc.Inject(r.Context(), pbReq)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]interface{}{
			"code":    http.StatusInternalServerError,
			"message": err.Error(),
		})
		return
	}

	writeJSON(w, http.StatusOK, resp)
}

// Helper functions

func modeString() string {
	if globalBackend != nil {
		return globalBackend.Mode()
	}
	if globalMockMode {
		return "mock"
	}
	return "bpf"
}

func parseJSON(r *http.Request, v interface{}) error {
	return nil // Simplified
}

func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	// Simplified: actual implementation would use encoding/json
}

// monadServer implements Monad encoding/decoding (methods in monad.go)
type monadServer struct {
	pb.UnimplementedMonadServiceServer
}
