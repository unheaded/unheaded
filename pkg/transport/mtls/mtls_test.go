// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package mtls

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	pqtls "unheaded/pkg/tls"
	"unheaded/pkg/tls/pqtest"
)

func TestGenerateRootCA(t *testing.T) {
	certPEM, keyPEM, err := GenerateRootCA(24 * time.Hour)
	if err != nil {
		t.Fatalf("GenerateRootCA: %v", err)
	}

	// Verify cert is valid PEM.
	block, _ := pem.Decode(certPEM)
	if block == nil || block.Type != "CERTIFICATE" {
		t.Fatal("invalid cert PEM")
	}

	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatalf("parse cert: %v", err)
	}

	if !cert.IsCA {
		t.Error("cert is not a CA")
	}
	if cert.Subject.CommonName != "Unheaded Root CA" {
		t.Errorf("unexpected CN: %s", cert.Subject.CommonName)
	}

	// Verify key is valid PEM.
	keyBlock, _ := pem.Decode(keyPEM)
	if keyBlock == nil || keyBlock.Type != "PRIVATE KEY" {
		t.Fatal("invalid key PEM: want PKCS #8")
	}
	// ADR-159: an mTLS link's two ends are the Kingdom's own, so its CA is
	// ML-DSA-87.
	if got := pqtls.CertAlg(cert); got != "ML-DSA-87" {
		t.Errorf("CA key is %s, want ML-DSA-87", got)
	}
}

func TestGenerateServiceCert(t *testing.T) {
	caCert, caKey, err := GenerateRootCA(24 * time.Hour)
	if err != nil {
		t.Fatalf("generate CA: %v", err)
	}

	certPEM, keyPEM, err := GenerateServiceCert(caCert, caKey, "gateway", 12*time.Hour)
	if err != nil {
		t.Fatalf("GenerateServiceCert: %v", err)
	}

	block, _ := pem.Decode(certPEM)
	if block == nil {
		t.Fatal("invalid cert PEM")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatalf("parse service cert: %v", err)
	}

	if cert.Subject.CommonName != "gateway.services.internal" {
		t.Errorf("unexpected CN: %s", cert.Subject.CommonName)
	}

	// Check SANs.
	foundDNS := false
	for _, dns := range cert.DNSNames {
		if dns == "gateway.services.internal" {
			foundDNS = true
		}
	}
	if !foundDNS {
		t.Error("missing SAN for gateway.services.internal")
	}

	foundIP := false
	for _, ip := range cert.IPAddresses {
		if ip.Equal(net.ParseIP("127.0.0.1")) {
			foundIP = true
		}
	}
	if !foundIP {
		t.Error("missing SAN for 127.0.0.1")
	}

	// Verify cert is signed by CA.
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(caCert)
	opts := x509.VerifyOptions{
		Roots:     pool,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	if _, err := cert.Verify(opts); err != nil {
		t.Errorf("cert verification failed: %v", err)
	}

	// Verify key is valid.
	keyBlock, _ := pem.Decode(keyPEM)
	if keyBlock == nil || keyBlock.Type != "PRIVATE KEY" {
		t.Fatal("invalid service key PEM: want PKCS #8")
	}
	if got := pqtls.CertAlg(cert); got != "ML-DSA-87" {
		t.Errorf("service key is %s, want ML-DSA-87", got)
	}
}

func TestWritePKI(t *testing.T) {
	dir := t.TempDir()

	caCert, caKey, err := GenerateRootCA(24 * time.Hour)
	if err != nil {
		t.Fatalf("generate CA: %v", err)
	}

	services := []string{"gateway", "wotan", "dashboard"}
	if err := WritePKI(dir, caCert, caKey, services, 12*time.Hour); err != nil {
		t.Fatalf("WritePKI: %v", err)
	}

	// Verify files exist.
	for _, f := range []string{"root-ca.crt", "root-ca.key"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Errorf("missing %s: %v", f, err)
		}
	}
	for _, svc := range services {
		for _, ext := range []string{".crt", ".key"} {
			path := filepath.Join(dir, svc+ext)
			if _, err := os.Stat(path); err != nil {
				t.Errorf("missing %s: %v", path, err)
			}
		}
	}

	for _, name := range append([]string{"root-ca"}, services...) {
		info, err := os.Stat(filepath.Join(dir, name+".key"))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0600 {
			t.Errorf("%s.key: mode %o, want 0600", name, info.Mode().Perm())
		}
	}
}

func TestServerClientTLSConfig(t *testing.T) {
	dir := t.TempDir()

	caCert, caKey, err := GenerateRootCA(24 * time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := WritePKI(dir, caCert, caKey, []string{"server", "client"}, 12*time.Hour); err != nil {
		t.Fatal(err)
	}

	serverCfg := Config{PKIDir: dir, ServiceName: "server"}
	serverTLS, err := ServerTLSConfig(serverCfg)
	if err != nil {
		t.Fatalf("ServerTLSConfig: %v", err)
	}

	clientCfg := Config{PKIDir: dir, ServiceName: "client"}
	clientTLS, err := ClientTLSConfig(clientCfg)
	if err != nil {
		t.Fatalf("ClientTLSConfig: %v", err)
	}

	// Start a TLS server.
	ln, err := tls.Listen("tcp", "127.0.0.1:0", serverTLS)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}),
	}
	go srv.Serve(ln)
	defer srv.Close()

	// Connect as mTLS client.
	clientTLS.ServerName = "server.services.internal"
	httpClient := &http.Client{Transport: &http.Transport{TLSClientConfig: clientTLS}}

	resp, err := httpClient.Get("https://" + ln.Addr().String() + "/health")
	if err != nil {
		t.Fatalf("client request: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("expected 200, got %d", resp.StatusCode)
	}
}

func TestCertRotator(t *testing.T) {
	dir := t.TempDir()

	caCert, caKey, err := GenerateRootCA(24 * time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := WritePKI(dir, caCert, caKey, []string{"test"}, 12*time.Hour); err != nil {
		t.Fatal(err)
	}

	cfg := Config{PKIDir: dir, ServiceName: "test"}
	rotator, err := NewCertRotator(cfg)
	if err != nil {
		t.Fatalf("NewCertRotator: %v", err)
	}

	// Get certificate.
	cert, err := rotator.GetCertificate(nil)
	if err != nil || cert == nil {
		t.Fatalf("GetCertificate: %v", err)
	}

	// Get client certificate.
	clientCert, err := rotator.GetClientCertificate(nil)
	if err != nil || clientCert == nil {
		t.Fatalf("GetClientCertificate: %v", err)
	}

	// CA pool should be non-nil.
	pool := rotator.CAPool()
	if pool == nil {
		t.Error("CAPool returned nil")
	}

	// A new pair on disk is served without a restart.
	rotator.Start(5 * time.Millisecond)
	defer rotator.Stop()
	writeService(t, dir, caCert, caKey, "test", 12*time.Hour)
	want, err := tls.LoadX509KeyPair(filepath.Join(dir, "test.crt"), filepath.Join(dir, "test.key"))
	if err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		s, _ := rotator.GetCertificate(nil)
		c, _ := rotator.GetClientCertificate(nil)
		if bytes.Equal(s.Certificate[0], want.Certificate[0]) && bytes.Equal(c.Certificate[0], want.Certificate[0]) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the new certificate is never served")
		}
	}
}

// TestMTLSServiceConnection verifies two services can connect via mTLS.
func TestMTLSServiceConnection(t *testing.T) {
	dir := t.TempDir()

	caCert, caKey, err := GenerateRootCA(24 * time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := WritePKI(dir, caCert, caKey, []string{"alice", "bob"}, 12*time.Hour); err != nil {
		t.Fatal(err)
	}

	// Alice server setup
	aliceCfg := Config{PKIDir: dir, ServiceName: "alice"}
	aliceTLS, err := ServerTLSConfig(aliceCfg)
	if err != nil {
		t.Fatalf("alice ServerTLSConfig: %v", err)
	}

	// Bob client setup
	bobCfg := Config{PKIDir: dir, ServiceName: "bob"}
	bobTLS, err := ClientTLSConfig(bobCfg)
	if err != nil {
		t.Fatalf("bob ClientTLSConfig: %v", err)
	}

	// Start alice server
	ln, err := tls.Listen("tcp", "127.0.0.1:0", aliceTLS)
	if err != nil {
		t.Fatalf("alice listen: %v", err)
	}
	defer ln.Close()

	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			w.Write([]byte("Hello from alice"))
		}),
	}
	go srv.Serve(ln)
	defer srv.Close()

	// Bob connects to alice
	bobTLS.ServerName = "alice.services.internal"
	client := &http.Client{
		Transport: &http.Transport{
			TLSClientConfig: bobTLS,
		},
	}

	resp, err := client.Get("https://" + ln.Addr().String() + "/api/v1/test")
	if err != nil {
		t.Fatalf("bob request to alice: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Errorf("expected 200, got %d", resp.StatusCode)
	}
}

// TestMTLSRejectWithoutCert verifies requests without client cert are rejected.
func TestMTLSRejectWithoutCert(t *testing.T) {
	dir := t.TempDir()

	caCert, caKey, err := GenerateRootCA(24 * time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := WritePKI(dir, caCert, caKey, []string{"alice"}, 12*time.Hour); err != nil {
		t.Fatal(err)
	}

	aliceCfg := Config{PKIDir: dir, ServiceName: "alice"}
	aliceTLS, err := ServerTLSConfig(aliceCfg)
	if err != nil {
		t.Fatalf("alice ServerTLSConfig: %v", err)
	}

	// Start alice server
	ln, err := tls.Listen("tcp", "127.0.0.1:0", aliceTLS)
	if err != nil {
		t.Fatalf("alice listen: %v", err)
	}
	defer ln.Close()

	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		}),
	}
	go srv.Serve(ln)
	defer srv.Close()

	// Try to connect without client certificate
	// We expect the TLS handshake to fail
	noClientTLS := &tls.Config{
		InsecureSkipVerify: true, // Skip CA verification to focus on client cert
	}
	client := &http.Client{
		Transport: &http.Transport{
			TLSClientConfig: noClientTLS,
		},
	}

	resp, err := client.Get("https://" + ln.Addr().String() + "/api/v1/test")
	if err == nil {
		_ = resp.Body.Close()
		t.Fatal("expected handshake error without client cert, but request succeeded")
	}
}

// writeService puts a certificate for svc, signed by the CA, into dir.
func writeService(t *testing.T, dir string, caCert, caKey []byte, svc string, validity time.Duration) {
	t.Helper()
	cert, key, err := GenerateServiceCert(caCert, caKey, svc, validity)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, svc+".crt"), cert, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, svc+".key"), key, 0o600); err != nil {
		t.Fatal(err)
	}
}

// An expired certificate, or one from another CA, gets no session, whichever
// end presents it.
func TestMTLSRejectsExpiredAndForeignCerts(t *testing.T) {
	dir, foreign := t.TempDir(), t.TempDir()
	caCert, caKey, err := GenerateRootCA(24 * time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := WritePKI(dir, caCert, caKey, []string{"good"}, time.Hour); err != nil {
		t.Fatal(err)
	}
	writeService(t, dir, caCert, caKey, "expired", -time.Hour)
	otherCert, otherKey, err := GenerateRootCA(24 * time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	writeService(t, foreign, otherCert, otherKey, "foreign", time.Hour)
	// It trusts our CA; ours does not know the one that signed it.
	if err := os.WriteFile(filepath.Join(foreign, "root-ca.crt"), caCert, 0o644); err != nil {
		t.Fatal(err)
	}
	good, expired, other := Config{PKIDir: dir, ServiceName: "good"}, Config{PKIDir: dir, ServiceName: "expired"}, Config{PKIDir: foreign, ServiceName: "foreign"}
	for _, c := range []struct {
		name           string
		server, client Config
		ok             bool
	}{
		{"both good", good, good, true},
		{"expired client", good, expired, false},
		{"expired server", expired, good, false},
		{"client of another CA", good, other, false},
		{"server of another CA", other, good, false},
	} {
		srv, err := ServerTLSConfig(c.server)
		if err != nil {
			t.Fatal(err)
		}
		cli, err := ClientTLSConfig(c.client)
		if err != nil {
			t.Fatal(err)
		}
		cli.ServerName = "localhost"
		if _, err := pqtest.Handshake(t, srv, cli); (err == nil) != c.ok {
			t.Errorf("%s: handshake err = %v, want a session: %v", c.name, err, c.ok)
		}
	}
}
