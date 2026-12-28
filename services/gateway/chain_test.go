// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package gateway

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/logger"
	"unheaded/services/gateway/config"
)

// Every request passes the login, the limiter and the CORS rules the
// configuration switches on.
func TestChainHasLoginLimitAndCORS(t *testing.T) {
	key := rand.Text()
	cfg := config.DefaultConfig()
	cfg.Wotan.Enabled = false
	cfg.Auth.Enabled, cfg.Auth.APIKeys = true, []string{key}
	cfg.RateLimit.RequestsPerSec, cfg.RateLimit.BurstSize = 0, 3
	cfg.CORS.AllowedOrigins = []string{"https://a.example"}
	gw, err := New(cfg, newTestLogger())
	if err != nil {
		t.Fatal(err)
	}
	h := gw.buildHandler()
	for i, c := range []struct {
		key  string
		want int
	}{
		{"", http.StatusUnauthorized},
		{key + "x", http.StatusUnauthorized},
		{key, http.StatusNotFound}, // through to the router, which has no route
		{key, http.StatusTooManyRequests},
	} {
		r := httptest.NewRequest(http.MethodGet, "/x", nil)
		r.Header.Set("Origin", "https://a.example")
		if c.key != "" {
			r.Header.Set("X-API-Key", c.key)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != c.want {
			t.Errorf("request %d: %d, want %d", i+1, w.Code, c.want)
		}
		if got := w.Header().Get("Access-Control-Allow-Origin"); got != "https://a.example" {
			t.Errorf("request %d: allowed origin %q", i+1, got)
		}
	}
}

// A refused login is logged, counted and costs its address a request. A flood
// of them ends in 429 before the login is asked, and shuts out no one at
// another address.
func TestRefusedLoginsAreLimitedLoggedAndCounted(t *testing.T) {
	const burst, flood = 5, 50
	key := rand.Text()
	cfg := config.DefaultConfig()
	cfg.Wotan.Enabled = false
	cfg.Auth.Enabled, cfg.Auth.APIKeys = true, []string{key}
	cfg.RateLimit.RequestsPerSec, cfg.RateLimit.BurstSize = 0, burst
	var log bytes.Buffer
	gw, err := New(cfg, logger.New(&log))
	if err != nil {
		t.Fatal(err)
	}
	h := gw.buildHandler()
	send := func(addr, key string) int {
		r := httptest.NewRequest(http.MethodGet, "/x", nil)
		r.RemoteAddr = addr + ":4000"
		r.Header.Set("X-API-Key", key)
		// The word of a peer that is no trusted proxy: it buys no fresh limit
		// and charges no one else.
		r.Header.Set("X-Forwarded-For", "198.51.100.7")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	got := map[int]int{}
	for range flood {
		got[send("203.0.113.9", "wrong")]++
	}
	if got[http.StatusUnauthorized] != burst || got[http.StatusTooManyRequests] != flood-burst {
		t.Errorf("answers %v, want %d refused logins and then the limit", got, burst)
	}
	if n := strings.Count(log.String(), "HTTP request"); n != flood {
		t.Errorf("%d requests in the log, want %d", n, flood)
	}
	var scrape bytes.Buffer
	if err := gw.metrics.Gather(&scrape); err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf(`gateway_requests_total{method="GET",path="unmatched",status="4xx"} %d`, flood); !strings.Contains(scrape.String(), want) {
		t.Errorf("no %s in the scrape", want)
	}
	for _, addr := range []string{"203.0.113.10", "198.51.100.7"} {
		if code := send(addr, key); code != http.StatusNotFound {
			t.Errorf("%s got %d after another address's flood", addr, code)
		}
	}
}

// The gateway's own endpoints are on its listener, ahead of every route.
func TestSystemEndpointsAreServed(t *testing.T) {
	gw := newTestGateway(t)
	gw.cfg.Server.HTTPPort = 0
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := gw.Start(ctx); err != nil { // sets the handler and shuts down
		t.Fatal(err)
	}
	for _, path := range []string{"/health", "/health/live", "/health/ready", "/ready", "/metrics", "/_routes"} {
		w := httptest.NewRecorder()
		gw.httpServer.Handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusOK {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
}

// With a certificate the listener speaks TLS, and only to clients that take a
// post-quantum key exchange (ADR-159).
func TestListenerTakesNoClassicalClient(t *testing.T) {
	ts := httptest.NewUnstartedServer(nil)
	ts.StartTLS()
	pair := ts.TLS.Certificates[0]
	ts.Close()
	der, err := x509.MarshalPKCS8PrivateKey(pair.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(ts.Certificate())
	dir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.Wotan.Enabled = false
	cfg.Server.TLSCertFile, cfg.Server.TLSKeyFile = filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	for path, block := range map[string]*pem.Block{
		cfg.Server.TLSCertFile: {Type: "CERTIFICATE", Bytes: pair.Certificate[0]},
		cfg.Server.TLSKeyFile:  {Type: "PRIVATE KEY", Bytes: der},
	} {
		if err := os.WriteFile(path, pem.EncodeToMemory(block), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	l, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Server.HTTPPort = l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	gw, err := New(cfg, newTestLogger())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- gw.Start(ctx) }()
	defer func() { cancel(); <-done }()

	addr := fmt.Sprintf("127.0.0.1:%d", cfg.Server.HTTPPort)
	dial := func(curves ...tls.CurveID) error {
		c, err := tls.Dial("tcp", addr, &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS13, CurvePreferences: curves})
		if err == nil {
			_ = c.Close()
		}
		return err
	}
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if err = dial(); err == nil {
			break
		}
		select {
		case serr := <-done:
			done <- serr
			t.Fatalf("the gateway ended: %v", serr)
		default:
		}
		if time.Now().After(end) {
			t.Fatalf("no TLS on the listener: %v", err)
		}
	}
	if dial(tls.X25519) == nil {
		t.Error("a client with X25519 alone was served")
	}
}
