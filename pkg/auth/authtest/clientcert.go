// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package authtest

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	pqtls "unheaded/pkg/tls"
)

// ClientCerts is a deployment's CA as a service sees it: its rule for client
// certificates, and what connections with certificates of three kinds look like
// to a handler.
type ClientCerts struct {
	Rule *pqtls.ClientCerts
	// Allowed was signed by the CA and is named "prober", which the rule
	// allows; Unnamed was signed by it under another name; Foreign was signed
	// by another CA.
	Allowed, Unnamed, Foreign *tls.ConnectionState
}

// NewClientCerts makes the CA and service's own certificate, names them in the
// environment with UNHEADED_TLS_MTLS_ENABLED at mode, and reads service's rule from there.
func NewClientCerts(t testing.TB, service, mode string) *ClientCerts {
	t.Helper()
	ca, err := pqtls.NewCA()
	if err != nil {
		t.Fatal(err)
	}
	other, err := pqtls.NewCA()
	if err != nil {
		t.Fatal(err)
	}
	conn := func(ca *pqtls.CA, name string) *tls.ConnectionState {
		sc, err := ca.IssueCert(pqtls.CertRequest{ServiceName: name, TTL: time.Hour})
		if err != nil {
			t.Fatal(err)
		}
		b, _ := pem.Decode(sc.CertPEM)
		leaf, err := x509.ParseCertificate(b.Bytes)
		if err != nil {
			t.Fatal(err)
		}
		return &tls.ConnectionState{HandshakeComplete: true, Version: tls.VersionTLS13, PeerCertificates: []*x509.Certificate{leaf}}
	}
	own, err := ca.IssueCert(pqtls.CertRequest{ServiceName: service, TTL: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for name, f := range map[string]struct {
		key string
		pem []byte
	}{"ca.pem": {pqtls.EnvCACert, ca.CertPEM()}, "svc.pem": {pqtls.EnvCert, own.CertPEM}, "svc-key.pem": {pqtls.EnvKeyFile, own.KeyPEM}} {
		file := filepath.Join(dir, name)
		if err := os.WriteFile(file, f.pem, 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv(f.key, file)
	}
	t.Setenv(pqtls.EnvEnabled, "true")
	t.Setenv(pqtls.EnvMTLS, mode)
	t.Setenv(pqtls.EnvClientNames, "prober")
	rule, err := pqtls.ClientCertsFromEnv(service)
	if err != nil {
		t.Fatal(err)
	}
	return &ClientCerts{Rule: rule, Allowed: conn(ca, "prober"), Unnamed: conn(ca, "somebody"), Foreign: conn(other, "prober")}
}

// NetworkAlone is the rule of a service that asks nobody for a certificate, so
// its source gate opens by AUTH_ANONYMOUS_FROM alone (ADR-168 D8).
func NetworkAlone(t testing.TB, service string) *pqtls.ClientCerts {
	t.Helper()
	t.Setenv(pqtls.EnvMTLS, "false")
	rule, err := pqtls.ClientCertsFromEnv(service)
	if err != nil {
		t.Fatal(err)
	}
	return rule
}

// gateCases are what a front's source-gated route answers a caller without a
// session while client certificates are required (ADR-168 D5).
func (c *ClientCerts) gateCases(proxied http.Header) []gateCase {
	none := &tls.ConnectionState{HandshakeComplete: true}
	return []gateCase{
		{"no certificate, inside", GateClient + ":1", none, nil, false},
		{"an allowed certificate, inside", GateClient + ":1", c.Allowed, nil, true},
		{"an allowed certificate, outside", "192.168.50.50:1", c.Allowed, nil, false},
		{"a name that is not allowed", GateClient + ":1", c.Unnamed, nil, false},
		{"another CA", GateClient + ":1", c.Foreign, nil, false},
		{"a declared proxy's certificate, its client inside", "172.28.1.4:1", c.Allowed, proxied, false},
	}
}

// gateCase is one caller; the networks are GateNetworks and the declared proxy
// is GateProxy.
type gateCase struct {
	name   string
	remote string
	conn   *tls.ConnectionState
	header http.Header
	open   bool
}

// The networks, a client in them and the proxy of CheckGate.
const (
	GateNetworks = "172.28.0.0/16"
	GateClient   = "172.28.6.9"
	GateProxy    = "172.28.1.4/32"
)

// CheckGate asks h for each path as each case. proxied is how GateProxy names
// GateClient as its client.
func (c *ClientCerts) CheckGate(t *testing.T, h http.Handler, proxied http.Header, paths ...string) {
	t.Helper()
	for _, p := range paths {
		for _, g := range c.gateCases(proxied) {
			// A stream that opens would never end: its request does.
			ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
			r := httptest.NewRequestWithContext(ctx, http.MethodGet, p, nil)
			r.RemoteAddr, r.TLS = g.remote, g.conn
			if g.header != nil {
				r.Header = g.header.Clone()
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			cancel()
			want := http.StatusUnauthorized
			if g.open {
				want = http.StatusOK
			}
			if w.Code != want {
				t.Errorf("GET %s, %s: %d, want %d", p, g.name, w.Code, want)
			}
		}
	}
}
