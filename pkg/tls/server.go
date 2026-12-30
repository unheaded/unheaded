// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package tls

import (
	"crypto/tls"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

// ServerConfig holds the parameters for building a TLS server configuration.
type ServerConfig struct {
	// CertPEM is the server certificate in PEM format.
	CertPEM []byte
	// KeyPEM is the server private key in PEM format.
	KeyPEM []byte
	// CAPEM is the CA certificate used to verify client certs (mTLS).
	CAPEM []byte
	// RequireClientCert enables mTLS (RequireAndVerifyClientCert).
	// When false, the server still uses TLS but does not demand a client cert.
	//
	// Deprecated: it is ClientCerts' CertRequire, or CertOff.
	RequireClientCert bool
	// ClientCerts is the mode (ADR-168 D8). "": what RequireClientCert says.
	ClientCerts ClientCertMode
	// ClientNames are the allowed names (ParseClientNames); "": every
	// certificate CAPEM signed.
	ClientNames string
	// Front: people reach this listener in a browser. It asks for a client
	// certificate and fails no handshake over one.
	Front bool
	// Service is the name in the client certificates' metrics; "": the program's.
	Service string
}

// NewServerTLSConfig builds a *tls.Config suitable for an mTLS HTTP/gRPC server.
//
// Enforced settings:
//   - TLS 1.3 minimum, the Browser key-exchange profile (pq.go)
//   - Cipher suites: TLS_AES_256_GCM_SHA384, TLS_CHACHA20_POLY1305_SHA256
//   - Client certificates as ClientCerts, ClientNames and Front say (clientcert.go)
func NewServerTLSConfig(cfg ServerConfig) (*tls.Config, error) {
	cert, err := tls.X509KeyPair(cfg.CertPEM, cfg.KeyPEM)
	if err != nil {
		return nil, errors.New("tls: failed to load server certificate: " + err.Error())
	}

	tlsCfg := &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS13,
		CipherSuites: []uint16{
			tls.TLS_AES_256_GCM_SHA384,
			tls.TLS_CHACHA20_POLY1305_SHA256,
		},
	}

	mode := cfg.ClientCerts
	if mode == "" {
		mode = CertOff
		if cfg.RequireClientCert {
			mode = CertRequire
		}
	}
	// An empty CA file must not read as "ask no client for a certificate".
	if mode != CertOff && len(cfg.CAPEM) == 0 {
		return nil, errors.New("tls: client certificates are asked for but there is no CA certificate to verify them with")
	}
	service := cfg.Service
	if service == "" {
		service = ProgramName()
	}
	rule, err := newClientCerts(service, mode, cfg.ClientNames, cfg.CAPEM)
	if err != nil {
		return nil, err
	}
	rule.front = cfg.Front
	rule.install(tlsCfg)
	if mode != CertOff {
		NoteCertificates(roleServer, "ca", "server-config", cfg.CAPEM)
	}

	// After ClientAuth is set, which the counters read. ADR-159: browsers and
	// scrapers reach this; no classical-only client.
	ApplyBrowser(tlsCfg)
	return tlsCfg, nil
}

// NewTLSServer creates an *http.Server with TLS configured from the given ServerConfig.
// addr is the listen address (e.g. ":8443").
func NewTLSServer(addr string, handler http.Handler, cfg ServerConfig) (*http.Server, error) {
	tlsCfg, err := NewServerTLSConfig(cfg)
	if err != nil {
		return nil, err
	}

	return &http.Server{
		Addr:              addr,
		Handler:           handler,
		TLSConfig:         tlsCfg,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}, nil
}

// ProgramName is this program's name in the metrics: that of its executable.
func ProgramName() string { return filepath.Base(os.Args[0]) }
