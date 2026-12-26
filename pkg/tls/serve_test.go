// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package tls_test

import (
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	pqtls "unheaded/pkg/tls"
	"unheaded/pkg/tls/pqtest"
)

func openPort(t *testing.T) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return ln
}

func serveBody(t *testing.T, c *http.Client, url string) {
	t.Helper()
	resp, err := c.Get(url)
	if err != nil {
		t.Errorf("%s: %v", url, err)
		return
	}
	defer func() { _ = resp.Body.Close() }()
	if b, _ := io.ReadAll(resp.Body); string(b) != "ok" {
		t.Errorf("%s: %d %q", url, resp.StatusCode, b)
	}
}

var okHandler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })

// One plain server on several addresses. net/http gives a server a TLS config
// of its own when it first serves (for HTTP/2), so the second listener found
// one, was wrapped in TLS with no certificate, and answered nobody.
func TestServePlainServerOnSeveralListeners(t *testing.T) {
	c := &http.Client{Timeout: 5 * time.Second}
	defer c.CloseIdleConnections()
	srv := &http.Server{Handler: okHandler, ReadHeaderTimeout: 5 * time.Second}
	defer func() { _ = srv.Close() }()
	first := openPort(t)
	go func() { _ = pqtls.Serve(srv, first) }()
	serveBody(t, c, "http://"+first.Addr().String()) // it serves: net/http has set its config
	for range 3 {
		ln := openPort(t)
		go func() { _ = pqtls.Serve(srv, ln) }()
		serveBody(t, c, "http://"+ln.Addr().String())
	}
}

// All at once, as the services start theirs: the race detector is the judge.
func TestServeListenersAtOnce(t *testing.T) {
	cert := pqtest.SelfSigned(t)
	served := &tls.Config{Certificates: []tls.Certificate{cert}}
	pqtls.ApplyStrict(served)
	trusts := &tls.Config{RootCAs: pqtest.Pool(cert), ServerName: "localhost"}
	pqtls.ApplyStrict(trusts)
	for name, srv := range map[string]*http.Server{
		"plain": {Handler: okHandler, ReadHeaderTimeout: 5 * time.Second},
		"tls":   {Handler: okHandler, ReadHeaderTimeout: 5 * time.Second, TLSConfig: served},
	} {
		t.Run(name, func(t *testing.T) {
			defer func() { _ = srv.Close() }()
			scheme, c := "http://", &http.Client{Timeout: 5 * time.Second}
			if name == "tls" {
				scheme, c = "https://", &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: trusts}}
			}
			defer c.CloseIdleConnections()
			var lns []net.Listener
			for range 4 {
				lns = append(lns, openPort(t))
			}
			for _, ln := range lns {
				go func() { _ = pqtls.Serve(srv, ln) }()
			}
			for _, ln := range lns {
				serveBody(t, c, scheme+ln.Addr().String())
			}
		})
	}
}

// A config somebody gave is TLS even when it holds no certificate: the
// listener refuses every client, and never answers in plain text.
func TestServeNeverFallsBackToPlain(t *testing.T) {
	c := &http.Client{Timeout: 5 * time.Second}
	defer c.CloseIdleConnections()
	srv := &http.Server{Handler: okHandler, ReadHeaderTimeout: 5 * time.Second, TLSConfig: &tls.Config{MinVersion: tls.VersionTLS13}}
	defer func() { _ = srv.Close() }()
	for range 2 {
		ln := openPort(t)
		go func() { _ = pqtls.Serve(srv, ln) }()
		resp, err := c.Get("http://" + ln.Addr().String())
		if err != nil {
			continue
		}
		b, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if string(b) == "ok" {
			t.Error("a server with a TLS config answered in plain text")
		}
	}
}
