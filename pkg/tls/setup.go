// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package tls

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	stdlog "log"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
)

// Environment variables every service reads (S-IRON-GATE Phase 8, FND-017).
const (
	EnvEnabled = "UNHEADED_TLS_ENABLED"
	EnvCACert  = "UNHEADED_TLS_CA_CERT"
	EnvCert    = "UNHEADED_TLS_CERT"
	EnvKeyFile = "UNHEADED_TLS_KEY_FILE"
	// EnvMTLS says whether a caller must show a certificate: "true" (the
	// default), "ask" or "false" (ParseClientCertMode, ADR-168 D8).
	EnvMTLS = "UNHEADED_TLS_MTLS_ENABLED"
	// EnvProfile picks an HTTP listener's key-exchange profile (ADR-159).
	// Unset or "browser": the ML-KEM-1024 groups and X25519MLKEM768, because
	// browsers and third-party tools (curl, a scraper) reach every HTTP
	// listener's pages, /health and /metrics, and most offer no 1024 group
	// yet; a client that does is given one. "strict": the ML-KEM-1024
	// groups only, for a listener nothing but the Kingdom's own binaries
	// reaches. "preferred" is browser's old name. Neither admits a
	// classical-only client.
	EnvProfile = "UNHEADED_TLS_PROFILE"
)

// listenerProfile is the profile UNHEADED_TLS_PROFILE's value names.
func listenerProfile(env string) (string, error) {
	switch env {
	case "", ProfileBrowser, "preferred":
		return ProfileBrowser, nil
	case ProfileStrict:
		return ProfileStrict, nil
	}
	return "", fmt.Errorf("tls: %s=%q: want browser or strict", EnvProfile, env)
}

// ServiceTLSConfig is loaded from environment variables. All fields are optional.
// When Enabled is false, the TLS layer is a no-op and services run over plain HTTP.
type ServiceTLSConfig struct {
	// Enabled is true when UNHEADED_TLS_ENABLED=true.
	Enabled bool
	// CertFile is the path to the PEM-encoded service certificate (UNHEADED_TLS_CERT).
	CertFile string
	// KeyFile is the path to the PEM-encoded service private key (UNHEADED_TLS_KEY_FILE).
	KeyFile string
	// CAFile is the path to the PEM-encoded CA certificate (UNHEADED_TLS_CA_CERT).
	CAFile string
	// ClientCertMode is UNHEADED_TLS_MTLS_ENABLED as written: "" and "true"
	// require a client certificate, "ask", "false". Any other value is an error
	// where the listener is built.
	ClientCertMode string
	// ClientNames is UNHEADED_TLS_CLIENT_NAMES (ParseClientNames).
	ClientNames string
	// Front is set by the code of a program people reach in a browser, never
	// by a setting: its listener asks for a client certificate and fails no
	// handshake over it, whatever the mode; its handler requires one
	// (pkg/auth's source gate).
	Front bool
	// Service is the name in the client certificates' metrics; "": the
	// program's (ProgramName).
	Service string
	// Profile is UNHEADED_TLS_PROFILE: "" or "browser" (its old name
	// "preferred" too), or "strict".
	Profile string
}

// LoadServiceTLSConfig reads TLS configuration from environment variables.
// Returns a config with Enabled=false when UNHEADED_TLS_ENABLED is not "true",
// allowing non-TLS operation with zero code changes.
func LoadServiceTLSConfig() ServiceTLSConfig {
	cfg := ServiceTLSConfig{
		Enabled:        Enabled(),
		CertFile:       strings.TrimSpace(os.Getenv(EnvCert)),
		KeyFile:        strings.TrimSpace(os.Getenv(EnvKeyFile)),
		CAFile:         strings.TrimSpace(os.Getenv(EnvCACert)),
		ClientCertMode: os.Getenv(EnvMTLS),
		ClientNames:    os.Getenv(EnvClientNames),
		Profile:        strings.ToLower(strings.TrimSpace(os.Getenv(EnvProfile))),
	}
	return cfg
}

// Enabled reports whether UNHEADED_TLS_ENABLED is exactly "true".
func Enabled() bool { return os.Getenv(EnvEnabled) == "true" }

// ServesTLS reports whether this process's own listener is TLS: TLS is on
// and it has a certificate and key (UNHEADED_TLS_CERT, UNHEADED_TLS_KEY_FILE).
// A client-only unit (one that dials TLS services but serves plain HTTP on
// loopback) sets UNHEADED_TLS_ENABLED and UNHEADED_TLS_CA_CERT only.
func ServesTLS() bool {
	return Enabled() && strings.TrimSpace(os.Getenv(EnvCert)) != "" && strings.TrimSpace(os.Getenv(EnvKeyFile)) != ""
}

// Scheme is "https" when UNHEADED_TLS_ENABLED=true, else "http": the scheme
// for a URL to another first-party service.
func Scheme() string {
	if Enabled() {
		return "https"
	}
	return "http"
}

// BaseURL turns a host:port into a URL with Scheme(). A value that already
// has a scheme is kept as written (minus a trailing slash): an explicit
// http:// names a third-party plaintext endpoint on purpose.
func BaseURL(hostport string) string {
	s := strings.TrimRight(strings.TrimSpace(hostport), "/")
	if strings.Contains(s, "://") {
		return s
	}
	return Scheme() + "://" + s
}

// EndpointURL turns an endpoint written as "host:port" or
// "scheme://host:port" into a base URL. An explicit scheme wins; otherwise
// a first-party listener (tlsCapable: it serves through pkg/tls) gets
// Scheme(), and anything else plain http.
func EndpointURL(endpoint string, tlsCapable bool) string {
	s := strings.TrimRight(strings.TrimSpace(endpoint), "/")
	if strings.Contains(s, "://") {
		return s
	}
	if tlsCapable {
		return Scheme() + "://" + s
	}
	return "http://" + s
}

// ServerTLSConfig builds the listener config from cfg, or explains what is
// missing. It never returns a nil config without an error.
func (cfg ServiceTLSConfig) ServerTLSConfig() (*tls.Config, error) {
	if cfg.CertFile == "" {
		return nil, fmt.Errorf("tls: %s=true but %s is not set", EnvEnabled, EnvCert)
	}
	if cfg.KeyFile == "" {
		return nil, fmt.Errorf("tls: %s=true but %s is not set", EnvEnabled, EnvKeyFile)
	}
	certPEM, err := os.ReadFile(cfg.CertFile)
	if err != nil {
		return nil, fmt.Errorf("tls: read %s: %w", EnvCert, err)
	}
	keyPEM, err := os.ReadFile(cfg.KeyFile)
	if err != nil {
		return nil, fmt.Errorf("tls: read %s: %w", EnvKeyFile, err)
	}
	mode, err := ParseClientCertMode(cfg.ClientCertMode)
	if err != nil {
		return nil, err
	}
	var caPEM []byte
	if mode != CertOff {
		if caPEM, err = cfg.readCA(); err != nil {
			return nil, err
		}
	}
	tlsCfg, err := NewServerTLSConfig(ServerConfig{
		CertPEM:     certPEM,
		KeyPEM:      keyPEM,
		CAPEM:       caPEM,
		ClientCerts: mode,
		ClientNames: cfg.ClientNames,
		Front:       cfg.Front,
		Service:     cfg.Service,
	})
	if err != nil {
		return nil, err
	}
	profile, err := listenerProfile(cfg.Profile)
	if err != nil {
		return nil, err
	}
	if profile == ProfileStrict {
		ApplyStrict(tlsCfg)
	} else {
		ApplyBrowser(tlsCfg)
	}
	return tlsCfg, nil
}

// readCA reads the CA that client certificates are checked against.
func (cfg ServiceTLSConfig) readCA() ([]byte, error) {
	if cfg.CAFile == "" {
		return nil, fmt.Errorf("tls: client certificates (%s) need %s", EnvMTLS, EnvCACert)
	}
	caPEM, err := os.ReadFile(cfg.CAFile)
	if err != nil {
		return nil, fmt.Errorf("tls: read %s: %w", EnvCACert, err)
	}
	return caPEM, nil
}

// ConfigureServer installs TLS on srv from the environment. With
// UNHEADED_TLS_ENABLED=true it sets srv.TLSConfig (TLS 1.3 and the
// listener's key-exchange profile: Browser unless UNHEADED_TLS_PROFILE=strict)
// and returns true; any
// missing or unreadable file is an error, never a plaintext listener. With
// TLS off it leaves srv alone and, when srv.Addr is not a loopback address,
// logs a WARN naming FND-017 so a plaintext service on the network stays
// visible. Serve or ListenAndServe then start the right kind of listener.
//
// Every caller must show a certificate the deployment CA signed, unless
// UNHEADED_TLS_MTLS_ENABLED says otherwise. A program people reach in a
// browser calls ConfigureFront.
func ConfigureServer(srv *http.Server) (bool, error) { return configure(srv, false) }

// ConfigureFront is ConfigureServer for a program people reach in a browser
// (ServiceTLSConfig.Front).
func ConfigureFront(srv *http.Server) (bool, error) { return configure(srv, true) }

func configure(srv *http.Server, front bool) (bool, error) {
	if srv == nil {
		return false, errors.New("tls: ConfigureServer: nil server")
	}
	cfg := LoadServiceTLSConfig()
	cfg.Front = front
	if !cfg.Enabled {
		if !IsLoopbackListenAddr(srv.Addr) {
			warnPlaintext(srv.Addr)
		}
		return false, nil
	}
	tlsCfg, err := cfg.ServerTLSConfig()
	if err != nil {
		return false, err
	}
	srv.TLSConfig = tlsCfg
	return true, nil
}

// ListenAndServe starts srv as TLS when it has a TLSConfig
// (ConfigureServer), else as plain HTTP. The TLS listener is this
// package's (NewListener): srv.TLSConfig must hold its certificate.
func ListenAndServe(srv *http.Server) error {
	if servingConfig(srv) == nil {
		return srv.ListenAndServe()
	}
	addr := srv.Addr
	if addr == "" {
		addr = ":https"
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	defer func() { _ = ln.Close() }()
	return Serve(srv, ln)
}

// Serve is ListenAndServe on a listener the caller opened. One server may
// serve several: whether it is TLS is decided at the first and holds for all,
// so every listener of a server goes through here, none through srv.Serve.
func Serve(srv *http.Server, ln net.Listener) error {
	cfg := servingConfig(srv)
	if cfg == nil {
		return srv.Serve(ln)
	}
	return srv.Serve(NewListener(ln, cfg))
}

// serverErrors is net/http's error log on a listener of ours. The line of a
// failed handshake holds text of the caller's certificate, of any length and
// before anything is known of the caller: it is cut, and counts with the
// refusals of its address (mayLog). Of the lines a peer causes by the way it
// speaks HTTP/2, one for each frame if it likes, most name no address: they
// are cut too and share one budget. Every other line, a panic's stack among
// them, goes on as it would without this.
type serverErrors struct{}

const handshakeError = "http: TLS handshake error from "

func (serverErrors) Write(p []byte) (int, error) {
	line := string(p)
	if rest, ok := strings.CutPrefix(line, handshakeError); ok {
		addr, _, _ := strings.Cut(rest, ": ")
		host, _, err := net.SplitHostPort(addr)
		if err != nil {
			host = addr
		}
		if !mayLog("http "+host, time.Now()) {
			refusalsNotLogged.Inc()
			return len(p), nil
		}
		line = cut(strings.TrimSpace(line), 300)
	} else if peerSpokeHTTP2Badly(line) {
		if !mayLog("http2", time.Now()) {
			refusalsNotLogged.Inc()
			return len(p), nil
		}
		line = cut(strings.TrimSpace(line), 300)
	}
	_ = stdlog.Output(2, line)
	return len(p), nil
}

func peerSpokeHTTP2Badly(line string) bool {
	return strings.HasPrefix(line, "http2: ") && !strings.HasPrefix(line, "http2: panic serving ") ||
		strings.HasPrefix(line, "timeout waiting for SETTINGS frames from ") ||
		strings.HasPrefix(line, "timeout waiting for PING response")
}

var plaintextWarned sync.Map

func warnPlaintext(addr string) {
	if _, dup := plaintextWarned.LoadOrStore(addr, true); dup {
		return
	}
	log.Warn().Str("addr", addr).
		Msg("plaintext listener on non-loopback address (FND-017): set UNHEADED_TLS_ENABLED=true with UNHEADED_TLS_CERT/UNHEADED_TLS_KEY_FILE/UNHEADED_TLS_CA_CERT")
}

// IsLoopbackListenAddr reports whether a listen address binds loopback
// only. ":port", "0.0.0.0" and "[::]" bind every interface.
func IsLoopbackListenAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	return IsLoopbackHost(host)
}

// IsLoopbackHost reports whether host (a name or IP, no port) is loopback.
func IsLoopbackHost(host string) bool {
	host = strings.Trim(host, "[]")
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// MaybeWrapServer creates an *http.Server for addr with TLS from the
// environment (ConfigureServer). With TLS off it is a plain server with
// the same timeouts; with TLS asked for but misconfigured it returns an
// error and no server.
//
// Usage:
//
//	srv, tlsEnabled, err := tls.MaybeWrapServer(":8443", handler)
//	if err != nil { log.Fatal(err) }  // never fall back to plaintext
//	tls.ListenAndServe(srv)
func MaybeWrapServer(addr string, handler http.Handler) (srv *http.Server, tlsEnabled bool, err error) {
	return wrapServer(addr, handler, ConfigureServer)
}

// MaybeWrapFront is MaybeWrapServer for a program people reach in a browser
// (ConfigureFront).
func MaybeWrapFront(addr string, handler http.Handler) (srv *http.Server, tlsEnabled bool, err error) {
	return wrapServer(addr, handler, ConfigureFront)
}

func wrapServer(addr string, handler http.Handler, configure func(*http.Server) (bool, error)) (srv *http.Server, tlsEnabled bool, err error) {
	// The TLS path in pkg/tls/server.go sets these; this plaintext path did
	// not, leaving the non-TLS listener exposed to slowloris. gosec G112.
	srv = &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	on, err := configure(srv)
	if err != nil {
		return nil, false, err
	}
	return srv, on, nil
}

// ClientTLSConfigFromEnv is the client side of an internal link: nil and
// false with TLS off; with UNHEADED_TLS_ENABLED=true a Strict TLS 1.3
// config that trusts only the deployment CA (UNHEADED_TLS_CA_CERT, required)
// and shows this process's client certificate when one is named (ClientPair).
// The server name is verified
// against the dialled host, so the certificate's SANs must name it.
func ClientTLSConfigFromEnv() (*tls.Config, bool, error) {
	cfg := LoadServiceTLSConfig()
	if !cfg.Enabled {
		return nil, false, nil
	}
	if cfg.CAFile == "" {
		return nil, true, fmt.Errorf("tls: %s=true but %s is not set", EnvEnabled, EnvCACert)
	}
	caPEM, err := os.ReadFile(cfg.CAFile)
	if err != nil {
		return nil, true, fmt.Errorf("tls: read %s: %w", EnvCACert, err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		return nil, true, fmt.Errorf("tls: %s holds no PEM certificate", EnvCACert)
	}
	tlsCfg := ApplyStrict(&tls.Config{MinVersion: tls.VersionTLS13, RootCAs: pool})
	cert, err := LoadClientPair()
	if err != nil {
		return nil, true, err
	}
	if cert != nil {
		tlsCfg.Certificates = []tls.Certificate{*cert}
	}
	NoteCertificates(roleClient, "ca", cfg.CAFile, caPEM)
	return tlsCfg, true, nil
}

// ClientFromEnv returns the *http.Client a service uses for internal links
// (another first-party service): over TLS with ClientTLSConfigFromEnv when
// UNHEADED_TLS_ENABLED=true, else plain. It is a fresh client with the
// given timeout (0: 30 s), never http.DefaultClient. Use it with BaseURL or
// an https:// URL; it trusts only the deployment CA, so it is not for
// public endpoints.
func ClientFromEnv(timeout time.Duration) (*http.Client, error) {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	tr, err := TransportFromEnv()
	if err != nil {
		return nil, err
	}
	return &http.Client{Timeout: timeout, Transport: tr}, nil
}

// TransportFromEnv is ClientFromEnv's transport: a clone of
// http.DefaultTransport with the internal-link TLS config when TLS is on.
func TransportFromEnv() (*http.Transport, error) {
	tlsCfg, _, err := ClientTLSConfigFromEnv()
	if err != nil {
		return nil, err
	}
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		base = &http.Transport{}
	}
	tr := base.Clone()
	if tlsCfg != nil {
		tr.TLSClientConfig = tlsCfg
	}
	return tr, nil
}

// TransportTrustingDeploymentCA is for a link that may lead to a public
// endpoint or to an internal one, such as an OIDC issuer (the built-in
// unheaded-auth or another provider): a clone of http.DefaultTransport
// that, when UNHEADED_TLS_ENABLED=true, trusts the system roots plus the
// deployment CA (UNHEADED_TLS_CA_CERT, required). Key exchange stays Go's
// default (hybrid first), since a public peer may not offer ML-KEM. This
// process's client certificate (ClientPair) is shown only to a server that
// names the deployment CA as one it accepts.
func TransportTrustingDeploymentCA() (*http.Transport, error) {
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		base = &http.Transport{}
	}
	tr := base.Clone()
	cfg := LoadServiceTLSConfig()
	if !cfg.Enabled {
		return tr, nil
	}
	if cfg.CAFile == "" {
		return nil, fmt.Errorf("tls: %s=true but %s is not set", EnvEnabled, EnvCACert)
	}
	caPEM, err := os.ReadFile(cfg.CAFile)
	if err != nil {
		return nil, fmt.Errorf("tls: read %s: %w", EnvCACert, err)
	}
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	if !pool.AppendCertsFromPEM(caPEM) {
		return nil, fmt.Errorf("tls: %s holds no PEM certificate", EnvCACert)
	}
	NoteCertificates(roleClient, "ca", cfg.CAFile, caPEM)
	tr.TLSClientConfig = ApplyOutbound(&tls.Config{MinVersion: tls.VersionTLS13, RootCAs: pool})
	cert, err := LoadClientPair()
	if err != nil {
		return nil, err
	}
	if cert != nil {
		tr.TLSClientConfig.GetClientCertificate = showOnlyWhereAsked(cert)
	}
	return tr, nil
}

// GRPCClientCredentialsFromEnv returns TLS transport credentials for a gRPC
// client of an internal service when UNHEADED_TLS_ENABLED=true (nil, false
// otherwise). The caller decides what a plaintext dial means
// (PlaintextGRPCCredentials).
func GRPCClientCredentialsFromEnv() (credentials.TransportCredentials, bool, error) {
	tlsCfg, on, err := ClientTLSConfigFromEnv()
	if err != nil || !on {
		return nil, on, err
	}
	return credentials.NewTLS(tlsCfg), true, nil
}

var plaintextGRPCWarned sync.Map

// PlaintextGRPCCredentials is the one place a first-party gRPC client gets
// plaintext transport credentials. It is refused (an error) when
// UNHEADED_TLS_ENABLED=true: a service that was told to use TLS never
// dials in the clear. Otherwise it logs a WARN once per reason.
func PlaintextGRPCCredentials(reason string) (credentials.TransportCredentials, error) {
	if Enabled() {
		return nil, fmt.Errorf("tls: plaintext gRPC (%s) refused: %s=true", reason, EnvEnabled)
	}
	if _, dup := plaintextGRPCWarned.LoadOrStore(reason, true); !dup {
		log.Warn().Str("link", reason).Msg("gRPC over plaintext (FND-017): set UNHEADED_TLS_ENABLED=true and UNHEADED_TLS_CA_CERT")
	}
	return insecure.NewCredentials(), nil
}

// MaybeCreateClient creates an *http.Client for internal links: TLS from
// the environment when enabled (ClientFromEnv), else a plain client.
func MaybeCreateClient() (*http.Client, error) {
	return ClientFromEnv(0)
}
