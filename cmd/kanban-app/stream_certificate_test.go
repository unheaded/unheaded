// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bufio"
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/auth/authtest"
	pqtls "unheaded/pkg/tls"
)

// The feed opened with a certificate that ends two seconds later, over a real
// listener, brings no card changes afterwards.
func TestStream_EndsWithTheCertificate(t *testing.T) {
	t.Setenv("AUTH_ISSUER_URL", "")
	t.Setenv("RATE_LIMIT_ENABLED", "false")
	f := authtest.New(t, "kanban-app", "dashboard-backend")
	ca, err := pqtls.NewCA()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	own, err := ca.IssueCert(pqtls.CertRequest{ServiceName: "kanban-app", TTL: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string][]byte{pqtls.EnvCACert: ca.CertPEM(), pqtls.EnvCert: own.CertPEM, pqtls.EnvKeyFile: own.KeyPEM} {
		p := filepath.Join(dir, k)
		if err := os.WriteFile(p, v, 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv(k, p)
	}
	t.Setenv(pqtls.EnvEnabled, "true")
	t.Setenv(pqtls.EnvMTLS, "true")

	g := newWellGate()
	g.attach(newMemWell(card("live")))
	s := newServerOnGate(Config{BasePath: "/kanban"}, g)
	t.Cleanup(s.cancel)
	s.streamCheck = 500 * time.Millisecond
	s.sync = s.newWellSync(time.Hour)
	s.sync.step(s.ctx)
	cfg := f.Config("kanban-app", "dashboard-backend")
	cfg.AnonymousFrom = []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}
	if cfg.ClientCerts, err = pqtls.ClientCertsFromEnv("kanban-app"); err != nil {
		t.Fatal(err)
	}
	h, err := s.buildHandler(cfg)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 5 * time.Second}
	if _, err := pqtls.ConfigureFront(srv); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = pqtls.Serve(srv, ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	short, err := ca.IssueCert(pqtls.CertRequest{ServiceName: "prober", TTL: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	pair, err := tls.X509KeyPair(short.CertPEM, short.KeyPEM)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(ca.CertPEM())
	cl := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS13}}}
	base := "https://" + ln.Addr().String()
	resp, err := cl.Get(base + "/api/v1/stream")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("control: the stream opens with a live certificate: %d", resp.StatusCode)
	}
	lines := make(chan string, 100)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(nil, 1<<20)
		for sc.Scan() {
			lines <- sc.Text()
		}
		close(lines)
	}()
	time.Sleep(3 * time.Second)
	again, err := cl.Get(base + "/api/v1/tasks")
	if err != nil {
		t.Fatal(err)
	}
	again.Body.Close()
	if again.StatusCode == 200 {
		t.Errorf("a new read with the ended certificate: 200")
	}
	time.Sleep(time.Second)
	c := card("live")
	c.Title = "AFTERTHEEND"
	s.broadcastUpdate("task.updated", &c)
	end := time.After(3 * time.Second)
	for {
		select {
		case l, ok := <-lines:
			if !ok {
				return
			}
			if strings.Contains(l, "AFTERTHEEND") {
				t.Errorf("new reads answer %d, and the open stream still brings card changes", again.StatusCode)
				return
			}
		case <-end:
			return
		}
	}
}
