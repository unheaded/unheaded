// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

// Package config provides configuration management for the API Gateway.
package config

import (
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"time"

	"unheaded/pkg/httputil"
	pqtls "unheaded/pkg/tls"
)

// Config holds all gateway configuration.
type Config struct {
	Server        ServerConfig        `json:"server"`
	Routes        []RouteConfig       `json:"routes"`
	RateLimit     RateLimitConfig     `json:"rate_limit"`
	Auth          AuthConfig          `json:"auth"`
	TLS           TLSConfig           `json:"tls"`
	CORS          CORSConfig          `json:"cors"`
	Circuit       CircuitConfig       `json:"circuit"`
	Wotan         WotanConfig         `json:"wotan"`
	Metrics       MetricsConfig       `json:"metrics"`
	AlphaServices AlphaServicesConfig `json:"alpha_services"`
}

// AlphaServicesConfig holds configuration for Alpha platform services.
type AlphaServicesConfig struct {
	TimeGuruHost string `json:"timeguru_host"`
}

// ServerConfig holds server-specific settings.
type ServerConfig struct {
	HTTPPort        int           `json:"http_port"`
	HTTP3Port       int           `json:"http3_port"`
	ReadTimeout     time.Duration `json:"read_timeout"`
	WriteTimeout    time.Duration `json:"write_timeout"`
	IdleTimeout     time.Duration `json:"idle_timeout"`
	ShutdownTimeout time.Duration `json:"shutdown_timeout"`
	MaxHeaderBytes  int           `json:"max_header_bytes"`
	EnableHTTP3     bool          `json:"enable_http3"`
	TLSCertFile     string        `json:"tls_cert_file"`
	TLSKeyFile      string        `json:"tls_key_file"`
}

// RouteConfig defines a route to a backend service.
type RouteConfig struct {
	Name           string           `json:"name"`
	PathPrefix     string           `json:"path_prefix"`
	StripPrefix    bool             `json:"strip_prefix"`
	Backends       []string         `json:"backends"`
	LoadBalancer   string           `json:"load_balancer"` // round_robin, random, least_conn
	HealthCheckURL string           `json:"health_check_url"`
	Timeout        time.Duration    `json:"timeout"`
	RetryCount     int              `json:"retry_count"`
	RetryDelay     time.Duration    `json:"retry_delay"`
	RateLimit      *RateLimitConfig `json:"rate_limit,omitempty"`
}

// DefaultMaxClients is how many client addresses the limiter keeps when the
// configuration does not say.
const DefaultMaxClients = 100000

// RateLimitConfig holds rate limiting settings.
type RateLimitConfig struct {
	Enabled        bool          `json:"enabled"`
	RequestsPerSec float64       `json:"requests_per_sec"`
	BurstSize      int           `json:"burst_size"`
	CleanupPeriod  time.Duration `json:"cleanup_period"`
	// MaxClients bounds the client addresses the limiter keeps, a few
	// hundred bytes each. New clients share one bucket while it is full; 0 is the
	// default.
	MaxClients int `json:"max_clients"`
	// TrustedProxies are the addresses and networks whose forwarding headers
	// are believed (httputil.TrustedProxies).
	TrustedProxies []string `json:"trusted_proxies"`
	// ClientIPv6Prefix is the length of the IPv6 network that has one bucket;
	// 0 is httputil.DefaultClientIPv6Prefix.
	ClientIPv6Prefix int `json:"client_ipv6_prefix"`
	// ClientAddrHeader names one header with the client's address alone, such
	// as X-Real-IP, to read from a trusted proxy in place of X-Forwarded-For.
	ClientAddrHeader string `json:"client_addr_header"`
}

// Proxies is whom the gateway believes about its clients, or an error that
// names the key that cannot be used.
func (c *RateLimitConfig) Proxies() (httputil.Proxies, error) {
	p, err := httputil.TrustedProxies(c.TrustedProxies)
	if err != nil {
		return httputil.Proxies{}, &ConfigError{Field: "rate_limit.trusted_proxies", Message: err.Error()}
	}
	if c.ClientAddrHeader != "" {
		if p, err = p.WithClientHeader(c.ClientAddrHeader); err != nil {
			return httputil.Proxies{}, &ConfigError{Field: "rate_limit.client_addr_header", Message: err.Error()}
		}
	}
	if c.ClientIPv6Prefix != 0 {
		if p, err = p.WithIPv6Prefix(c.ClientIPv6Prefix); err != nil {
			return httputil.Proxies{}, &ConfigError{Field: "rate_limit.client_ipv6_prefix", Message: err.Error()}
		}
	}
	return p, nil
}

// AuthConfig holds authentication settings.
type AuthConfig struct {
	Enabled       bool     `json:"enabled"`
	JWTSecret     string   `json:"jwt_secret"`
	JWTIssuer     string   `json:"jwt_issuer"`
	APIKeyHeader  string   `json:"api_key_header"`
	APIKeys       []string `json:"api_keys"`
	ExcludedPaths []string `json:"excluded_paths"`
}

// CORSConfig holds CORS settings.
type CORSConfig struct {
	Enabled          bool     `json:"enabled"`
	AllowedOrigins   []string `json:"allowed_origins"`
	AllowedMethods   []string `json:"allowed_methods"`
	AllowedHeaders   []string `json:"allowed_headers"`
	ExposedHeaders   []string `json:"exposed_headers"`
	AllowCredentials bool     `json:"allow_credentials"`
	MaxAge           int      `json:"max_age"`
}

// CircuitConfig holds circuit breaker settings.
type CircuitConfig struct {
	Enabled          bool          `json:"enabled"`
	FailureThreshold int           `json:"failure_threshold"`
	SuccessThreshold int           `json:"success_threshold"`
	Timeout          time.Duration `json:"timeout"`
	HalfOpenRequests int           `json:"half_open_requests"`
}

// WotanConfig holds event bus client settings.
type WotanConfig struct {
	Enabled     bool   `json:"enabled"`
	URL         string `json:"url"`
	GRPCAddr    string `json:"grpc_addr"` // host:port; streams need it (ADR-147 Phase 6)
	Topic       string `json:"topic"`
	ServiceName string `json:"service_name"`
}

// MetricsConfig holds metrics settings.
type MetricsConfig struct {
	Enabled bool   `json:"enabled"`
	Path    string `json:"path"`
}

// TLSConfig is the listener's TLS as every service has it, set in the file or
// by the UNHEADED_TLS_* variables. The certificate of ServerConfig, if one is
// named, takes the place of the one here.
type TLSConfig struct {
	// Enabled: the listener is TLS, or the gateway does not start. Default: false.
	Enabled bool `json:"enabled"`
	// CACertFile is the path to the CA certificate for verifying client certs.
	CACertFile string `json:"ca_cert_file"`
	// CertFile is the path to the gateway's TLS certificate.
	CertFile string `json:"cert_file"`
	// KeyFile is the path to the gateway's TLS private key.
	KeyFile string `json:"key_file"`
	// RequireClientCert enforces mTLS (client must present a certificate).
	RequireClientCert bool `json:"require_client_cert"`
	// clientCertMode is what the environment says in place of
	// RequireClientCert: UNHEADED_TLS_MTLS_ENABLED as written, "" when it
	// decides nothing.
	clientCertMode string
	clientNames    string
	// MinVersion is "1.3" or empty: there is no other.
	MinVersion string `json:"min_version"`
	// Profile is the key exchange, "browser" (default) or "strict" (ADR-159).
	Profile string `json:"profile"`
}

// DefaultConfig returns a configuration with sensible defaults.
func DefaultConfig() *Config {
	return &Config{
		Server: ServerConfig{
			HTTPPort:        21000,
			HTTP3Port:       21443,
			ReadTimeout:     30 * time.Second,
			WriteTimeout:    30 * time.Second,
			IdleTimeout:     120 * time.Second,
			ShutdownTimeout: 30 * time.Second,
			MaxHeaderBytes:  1 << 20, // 1MB
			EnableHTTP3:     false,
		},
		RateLimit: RateLimitConfig{
			Enabled:        true,
			RequestsPerSec: 100,
			BurstSize:      200,
			CleanupPeriod:  time.Minute,
			MaxClients:     DefaultMaxClients,
		},
		// #nosec G101 -- APIKeyHeader is an HTTP header NAME, not a key value
		Auth: AuthConfig{
			Enabled:      false,
			APIKeyHeader: "X-API-Key",
		},
		CORS: CORSConfig{
			Enabled:          true,
			AllowedOrigins:   []string{"*"},
			AllowedMethods:   []string{"GET", "POST", "PUT", "DELETE", "PATCH", "OPTIONS"},
			AllowedHeaders:   []string{"Content-Type", "Authorization", "X-Request-ID"},
			ExposedHeaders:   []string{"X-Request-ID", "X-Trace-ID"},
			AllowCredentials: false,
			MaxAge:           86400,
		},
		Circuit: CircuitConfig{
			Enabled:          true,
			FailureThreshold: 5,
			SuccessThreshold: 2,
			Timeout:          30 * time.Second,
			HalfOpenRequests: 3,
		},
		Wotan: WotanConfig{
			Enabled:     true,
			URL:         "http://localhost:18000",
			GRPCAddr:    "localhost:18001",
			Topic:       "gateway.requests",
			ServiceName: "api-gateway",
		},
		Metrics: MetricsConfig{
			Enabled: true,
			Path:    "/metrics",
		},
		AlphaServices: AlphaServicesConfig{
			TimeGuruHost: "timeguru:19000",
		},
	}
}

// LoadFromFile loads configuration from a JSON file.
func LoadFromFile(path string) (*Config, error) {
	data, err := os.ReadFile(path) // #nosec G304 -- operator-supplied configuration file path
	if err != nil {
		return nil, err
	}

	cfg := DefaultConfig()
	if err := json.Unmarshal(data, cfg); err != nil {
		return nil, err
	}
	cfg.tlsFromEnv()
	cfg.proxiesFromEnv()

	return cfg, nil
}

// LoadFromEnv loads configuration from environment variables.
func LoadFromEnv() *Config {
	cfg := DefaultConfig()

	if port := os.Getenv("GATEWAY_HTTP_PORT"); port != "" {
		var p int
		if err := json.Unmarshal([]byte(port), &p); err == nil {
			cfg.Server.HTTPPort = p
		}
	}

	if secret := os.Getenv("GATEWAY_JWT_SECRET"); secret != "" {
		cfg.Auth.JWTSecret = secret
		cfg.Auth.Enabled = true
	}

	if wotanURL := os.Getenv("WOTAN_URL"); wotanURL != "" {
		cfg.Wotan.URL = wotanURL
	}
	if grpcAddr := os.Getenv("WOTAN_GRPC_ADDR"); grpcAddr != "" {
		cfg.Wotan.GRPCAddr = grpcAddr
	}

	if tlsCert := os.Getenv("GATEWAY_TLS_CERT"); tlsCert != "" {
		cfg.Server.TLSCertFile = tlsCert
	}

	if tlsKey := os.Getenv("GATEWAY_TLS_KEY"); tlsKey != "" {
		cfg.Server.TLSKeyFile = tlsKey
	}

	cfg.tlsFromEnv()
	cfg.proxiesFromEnv()

	// CORS configuration
	if origins := os.Getenv("GATEWAY_CORS_ORIGINS"); origins != "" {
		cfg.CORS.AllowedOrigins = splitAndTrim(origins, ",")
	}

	if corsEnabled := os.Getenv("GATEWAY_CORS_ENABLED"); corsEnabled == "false" {
		cfg.CORS.Enabled = false
	}

	// Tracing service name
	if serviceName := os.Getenv("GATEWAY_SERVICE_NAME"); serviceName != "" {
		cfg.Wotan.ServiceName = serviceName
	}

	// Alpha Services host configuration
	if host := os.Getenv("TIMEGURU_HOST"); host != "" {
		cfg.AlphaServices.TimeGuruHost = host
	}

	return cfg
}

// tlsFromEnv takes the UNHEADED_TLS_* variables over what the file says, when
// they switch TLS on.
func (c *Config) tlsFromEnv() {
	env := pqtls.LoadServiceTLSConfig()
	if !env.Enabled {
		return
	}
	c.TLS.Enabled = true
	for to, from := range map[*string]string{
		&c.TLS.CACertFile: env.CAFile, &c.TLS.CertFile: env.CertFile, &c.TLS.KeyFile: env.KeyFile, &c.TLS.Profile: env.Profile,
	} {
		if from != "" {
			*to = from
		}
	}
	// Clients show a certificate unless told otherwise, as at every service.
	// With a certificate of its own the gateway faces browsers, which have
	// none: there it has to be asked for.
	switch v := env.ClientCertMode; {
	case v != "":
		c.TLS.clientCertMode = v
	case c.Server.TLSCertFile == "":
		c.TLS.clientCertMode = "true"
	default:
		c.TLS.clientCertMode = "false"
	}
	c.TLS.RequireClientCert = c.TLS.clientCertMode == "true"
	c.TLS.clientNames = env.ClientNames
}

// proxiesFromEnv takes the three settings every service has for its proxies
// over what the file says, each where it is set. Validate judges them.
func (c *Config) proxiesFromEnv() {
	if v := strings.TrimSpace(os.Getenv(httputil.EnvTrustedProxies)); v != "" {
		c.RateLimit.TrustedProxies = strings.Split(v, ",")
	}
	if v := strings.TrimSpace(os.Getenv(httputil.EnvClientAddrHeader)); v != "" {
		c.RateLimit.ClientAddrHeader = v
	}
	if v := strings.TrimSpace(os.Getenv(httputil.EnvClientIPv6Prefix)); v != "" {
		bits, err := strconv.Atoi(v)
		if err != nil || bits == 0 {
			bits = -1 // refused, where 0 would be the default
		}
		c.RateLimit.ClientIPv6Prefix = bits
	}
}

// ListenerTLS is what the listener serves with. Enabled is false for plain HTTP.
func (c *Config) ListenerTLS() pqtls.ServiceTLSConfig {
	mode := c.TLS.clientCertMode
	if mode == "" {
		mode = strconv.FormatBool(c.TLS.Enabled && c.TLS.RequireClientCert)
	}
	l := pqtls.ServiceTLSConfig{
		Enabled:        c.TLS.Enabled,
		CertFile:       c.TLS.CertFile,
		KeyFile:        c.TLS.KeyFile,
		CAFile:         c.TLS.CACertFile,
		ClientCertMode: mode,
		ClientNames:    c.TLS.clientNames,
		Service:        "gateway",
		Profile:        c.TLS.Profile,
	}
	if c.Server.TLSCertFile != "" {
		l.Enabled, l.CertFile, l.KeyFile = true, c.Server.TLSCertFile, c.Server.TLSKeyFile
	}
	return l
}

// splitAndTrim splits a string by delimiter and trims whitespace from each part.
func splitAndTrim(s, delim string) []string {
	parts := strings.Split(s, delim)
	var result []string
	for _, p := range parts {
		trimmed := strings.TrimSpace(p)
		if trimmed != "" {
			result = append(result, trimmed)
		}
	}
	return result
}

// Validate validates the configuration.
func (c *Config) Validate() error {
	// Port 0 is valid - it tells the OS to assign any available port (useful for tests).
	// Only reject negative ports or ports greater than 65535.
	if c.Server.HTTPPort < 0 || c.Server.HTTPPort > 65535 {
		return &ConfigError{Field: "server.http_port", Message: "invalid port number"}
	}

	if c.RateLimit.MaxClients < 0 {
		return &ConfigError{Field: "rate_limit.max_clients", Message: "must not be negative"}
	}
	if _, err := c.RateLimit.Proxies(); err != nil {
		return err
	}

	if (c.Server.TLSCertFile == "") != (c.Server.TLSKeyFile == "") {
		return &ConfigError{Field: "server.tls_cert_file", Message: "a certificate and its key go together"}
	}
	if c.TLS.MinVersion != "" && c.TLS.MinVersion != "1.3" {
		return &ConfigError{Field: "tls.min_version", Message: "only 1.3 is served"}
	}

	if c.Auth.Enabled && c.Auth.JWTSecret == "" && len(c.Auth.APIKeys) == 0 {
		return &ConfigError{Field: "auth", Message: "JWT secret or API keys required when auth enabled"}
	}

	return nil
}

// ConfigError represents a configuration validation error.
type ConfigError struct {
	Field   string
	Message string
}

func (e *ConfigError) Error() string {
	return "config error: " + e.Field + ": " + e.Message
}
