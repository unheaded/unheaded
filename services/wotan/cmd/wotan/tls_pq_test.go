// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package main

import (
	"context"
	"crypto/tls"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/peer"

	pqtls "unheaded/pkg/tls"
	"unheaded/pkg/tls/pqtest"
	wotanClient "unheaded/pkg/wotan-client"
)

// ADR-105: Wotan's listeners negotiate a hybrid ML-KEM group. The tests read
// ConnectionState.CurveID, so re-pinning a classical curve turns them red.

// asksNobody is the rule of a Wotan told to ask for no client certificate:
// these tests are about the key exchange.
func asksNobody(t *testing.T) *pqtls.ClientCerts {
	t.Helper()
	t.Setenv(pqtls.EnvMTLS, "false")
	rule, err := pqtls.ListenerClientCerts("wotan")
	if err != nil {
		t.Fatal(err)
	}
	return rule
}

// Both listeners refuse a caller without a certificate when the environment
// says nothing, and Wotan does not start without a CA to check one with.
func TestWotanRequiresAClientCertificate(t *testing.T) {
	for _, k := range []string{pqtls.EnvEnabled, pqtls.EnvMTLS, pqtls.EnvClientNames, pqtls.EnvCACert} {
		t.Setenv(k, "")
	}
	if _, err := pqtls.ListenerClientCerts("wotan"); err == nil {
		t.Error("no CA and no error")
	}
	ca, err := pqtls.NewCA()
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(file, ca.CertPEM(), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(pqtls.EnvCACert, file)
	rule, err := pqtls.ListenerClientCerts("wotan")
	if err != nil {
		t.Fatal(err)
	}
	cert := pqtest.SelfSigned(t)
	for name, cfg := range map[string]*tls.Config{"http": httpTLSConfig(cert, rule), "grpc": grpcTLSConfig(cert, rule)} {
		if cfg.ClientAuth != tls.RequireAndVerifyClientCert || cfg.ClientCAs == nil {
			t.Errorf("%s: ClientAuth %v, CAs %v", name, cfg.ClientAuth, cfg.ClientCAs != nil)
		}
	}
	t.Setenv(pqtls.EnvMTLS, "yes")
	if _, err := pqtls.ListenerClientCerts("wotan"); err == nil {
		t.Error("a value that means nothing was taken")
	}
}

// TestHTTPTLSHybrid: the HTTP listener's config (Browser) with a default Go
// client negotiates a hybrid group over a real loopback socket, and refuses
// a client that offers classical groups only.
func TestHTTPTLSHybrid(t *testing.T) {
	cert := pqtest.SelfSigned(t)
	cfg := httpTLSConfig(cert, asksNobody(t))
	ln, err := tls.Listen("tcp", "127.0.0.1:0", cfg)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	done := make(chan error, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			done <- err
			return
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(pqtest.Timeout))
		done <- c.(*tls.Conn).Handshake()
	}()

	d := &net.Dialer{Timeout: pqtest.Timeout}
	conn, err := tls.DialWithDialer(d, "tcp", ln.Addr().String(),
		&tls.Config{RootCAs: pqtest.Pool(cert), ServerName: "localhost", MinVersion: tls.VersionTLS13})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	cs := conn.ConnectionState()
	_ = conn.Close()
	if err := <-done; err != nil {
		t.Fatalf("server handshake: %v", err)
	}
	pqtest.RequireHybrid(t, cs)

	go func() {
		if c, err := ln.Accept(); err == nil {
			_ = c.SetDeadline(time.Now().Add(pqtest.Timeout))
			done <- c.(*tls.Conn).Handshake()
			_ = c.Close()
		}
	}()
	conn, err = tls.DialWithDialer(d, "tcp", ln.Addr().String(), &tls.Config{RootCAs: pqtest.Pool(cert), ServerName: "localhost",
		MinVersion: tls.VersionTLS13, CurvePreferences: []tls.CurveID{tls.X25519, tls.CurveP256, tls.CurveP384}})
	if err == nil {
		_ = conn.Close()
		t.Fatal("a client with classical groups only got a connection")
	}
	if err := <-done; err == nil {
		t.Fatal("the listener finished a handshake with classical groups only")
	}
}

// startGRPC serves the health service with Wotan's gRPC TLS (Strict) and
// records the server-side negotiated group of each call.
func startGRPC(t *testing.T, cert tls.Certificate) (addr string, groups chan tls.CurveID) {
	t.Helper()
	groups = make(chan tls.CurveID, 4)
	record := func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, h grpc.UnaryHandler) (any, error) {
		if p, ok := peer.FromContext(ctx); ok {
			if ti, ok := p.AuthInfo.(credentials.TLSInfo); ok {
				select {
				case groups <- ti.State.CurveID:
				default:
				}
			}
		}
		return h(ctx, req)
	}
	srv := grpc.NewServer(grpc.Creds(credentials.NewTLS(grpcTLSConfig(cert, asksNobody(t)))), grpc.UnaryInterceptor(record))
	hs := health.NewServer()
	healthpb.RegisterHealthServer(srv, hs)
	hs.SetServingStatus("wotan", healthpb.HealthCheckResponse_SERVING)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(srv.Stop)
	return ln.Addr().String(), groups
}

func checkHealth(t *testing.T, addr string, cfg *tls.Config) (tls.ConnectionState, error) {
	t.Helper()
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(credentials.NewTLS(cfg)))
	if err != nil {
		t.Fatalf("grpc client: %v", err)
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), pqtest.Timeout)
	defer cancel()
	var p peer.Peer
	_, err = healthpb.NewHealthClient(conn).Check(ctx, &healthpb.HealthCheckRequest{Service: "wotan"}, grpc.Peer(&p))
	if err != nil {
		return tls.ConnectionState{}, err
	}
	ti, ok := p.AuthInfo.(credentials.TLSInfo)
	if !ok {
		t.Fatalf("peer auth info %T, want credentials.TLSInfo", p.AuthInfo)
	}
	return ti.State, nil
}

// TestGRPCTLSHybrid: wotan-client's TLS (Strict) against Wotan's gRPC TLS
// (Strict): both ends see a hybrid group.
func TestGRPCTLSHybrid(t *testing.T) {
	cert := pqtest.SelfSigned(t)
	addr, groups := startGRPC(t, cert)
	cfg := wotanClient.TLSConfig()
	cfg.RootCAs = pqtest.Pool(cert)
	cfg.ServerName = "localhost"
	cs, err := checkHealth(t, addr, cfg)
	if err != nil {
		t.Fatalf("Check over Strict TLS: %v", err)
	}
	pqtest.RequireHybrid(t, cs)
	select {
	case g := <-groups:
		if g != cs.CurveID {
			t.Errorf("server saw %v, client saw %v", g, cs.CurveID)
		}
	case <-time.After(pqtest.Timeout):
		t.Fatal("interceptor recorded no server-side group")
	}
}

// TestGRPCTLSRefusesClassicalPQ: an X25519-only client cannot reach Wotan gRPC.
func TestGRPCTLSRefusesClassicalPQ(t *testing.T) {
	cert := pqtest.SelfSigned(t)
	addr, _ := startGRPC(t, cert)
	cfg := &tls.Config{RootCAs: pqtest.Pool(cert), ServerName: "localhost", MinVersion: tls.VersionTLS13,
		CurvePreferences: []tls.CurveID{tls.X25519}}
	if cs, err := checkHealth(t, addr, cfg); err == nil {
		t.Fatalf("downgrade accepted: an X25519-only client negotiated %v with Wotan gRPC", cs.CurveID)
	}
}

// S-CNSA-NOW Phase 4: the gRPC listener is Strict (both ends ours), so it
// takes a mesh (ML-DSA-87) certificate when the deployment has one beside
// the HTTP listener's; until certificates are reissued it keeps the same
// one as HTTP.
func TestGRPCCertFiles(t *testing.T) {
	dir := t.TempDir()
	touch := func(name string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	httpCert, httpKey := touch("wotan.pem"), touch("wotan-key.pem")
	// Nothing beside it: the HTTP listener's own.
	if c, k, mesh := grpcCertFiles(httpCert, httpKey, "", ""); c != httpCert || k != httpKey || mesh {
		t.Fatalf("no mesh files: %s %s %v", c, k, mesh)
	}
	// Only one of the two: still the HTTP listener's (never half a pair).
	meshCert := touch("wotan-mesh.pem")
	if c, k, mesh := grpcCertFiles(httpCert, httpKey, "", ""); c != httpCert || k != httpKey || mesh {
		t.Fatalf("half a mesh pair was used: %s %s %v", c, k, mesh)
	}
	meshKey := touch("wotan-mesh-key.pem")
	if c, k, mesh := grpcCertFiles(httpCert, httpKey, "", ""); c != meshCert || k != meshKey || !mesh {
		t.Fatalf("the mesh pair beside the HTTP one was not used: %s %s %v", c, k, mesh)
	}
	// Named on the command line: those, whatever lies beside.
	other, otherKey := touch("other.pem"), touch("other-key.pem")
	if c, k, _ := grpcCertFiles(httpCert, httpKey, other, otherKey); c != other || k != otherKey {
		t.Fatalf("the flags were not honoured: %s %s", c, k)
	}
}
