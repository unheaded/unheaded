// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"crypto/tls"
	"encoding/base64"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/auth/authtest"
	"unheaded/pkg/httputil"
)

// RFC 6455's own sample.
var sampleNonce = base64.StdEncoding.EncodeToString([]byte("the sample nonce"))

const secretCard = "SECRETCARD"

func roadBoard(t *testing.T, anon, trusted string) (http.Handler, *authtest.Fixture) {
	t.Helper()
	t.Setenv("AUTH_ISSUER_URL", "")
	t.Setenv("RATE_LIMIT_ENABLED", "false")
	f := authtest.New(t, "kanban-app", "dashboard-backend")
	c := card("live")
	c.Title = secretCard
	g := newWellGate()
	g.attach(newMemWell(c))
	s := newServerOnGate(Config{BasePath: "/kanban"}, g)
	t.Cleanup(s.cancel)
	s.sync = s.newWellSync(time.Hour)
	s.sync.step(s.ctx)
	cfg := f.Config("kanban-app", "dashboard-backend")
	cfg.AnonymousFrom = []netip.Prefix{netip.MustParsePrefix(anon)}
	cfg.ClientCerts = authtest.NetworkAlone(t, "kanban-app") // the road decides, not a missing certificate
	p, err := httputil.ParseTrustedProxies(trusted)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Proxies = p
	h, err := s.buildHandler(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return h, f
}

// raw sends bytes and reads what comes in 150 ms.
func rawAnswer(t *testing.T, addr, req string) string {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	go func() { _, _ = io.WriteString(c, req) }()
	var b bytes.Buffer
	_ = c.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
	_, _ = io.Copy(&b, c)
	return b.String()
}

func leaks(s string) bool {
	return strings.Contains(s, secretCard) || strings.Contains(s, "unheaded_http_") || strings.Contains(s, "go_goroutines")
}

var gatedTargets = []string{"/api/v1/tasks", "/api/v1/tasks/live", "/api/v1/stream", "/ws", "/metrics"}

func TestRoad_RawHeadersH1(t *testing.T) {
	h, _ := roadBoard(t, "127.0.0.0/8", "10.9.9.9")
	srv := httptest.NewServer(h)
	defer srv.Close()
	addr := srv.Listener.Addr().String()
	for _, p := range gatedTargets { // it is open without a header
		if got := rawAnswer(t, addr, "GET "+p+" HTTP/1.1\r\nHost: x\r\n\r\n"); !leaks(got) {
			t.Fatalf("control %s: %.200q", p, got)
		}
	}
	hdrs := map[string]string{
		"spoofed":        "X-Forwarded-For: 127.0.0.1\r\n",
		"lower":          "x-forwarded-for: 127.0.0.1\r\n",
		"underscore":     "X_FORWARDED_FOR: 127.0.0.1\r\n",
		"mixed":          "X-Forwarded_For: 127.0.0.1\r\n",
		"empty":          "X-Forwarded-For:\r\n",
		"10000 hops":     "X-Forwarded-For: " + strings.Repeat("127.0.0.1,", 9999) + "127.0.0.1\r\n",
		"10000 lines":    strings.Repeat("X-Forwarded-For: 127.0.0.1\r\n", 10000),
		"nul":            "X-Forwarded-For: 127.0.0.1\x00\r\n",
		"high bytes":     "X-Forwarded-For: \xff\xfe\r\n",
		"bare cr":        "X-Forwarded-For: 127.0.0.1\rX: y\r\n",
		"bare lf":        "X-Forwarded-For: 127.0.0.1\nX: y\r\n",
		"obs-fold":       "X-Forwarded-For:\r\n 127.0.0.1\r\n",
		"space colon":    "X-Forwarded-For : 127.0.0.1\r\n",
		"tab value":      "X-Forwarded-For:\t127.0.0.1\t\r\n",
		"forwarded":      "Forwarded: for=127.0.0.1\r\n",
		"real":           "X-Real-IP: 127.0.0.1\r\n",
		"cf":             "CF-Connecting-IP: 127.0.0.1\r\n",
		"true":           "True-Client-IP: 127.0.0.1\r\n",
		"via":            "Via: 1.1 x\r\n",
		"prefix":         "X-Forwarded-Prefix: /kanban\r\n",
		"conn named":     "X-Forwarded-For: 127.0.0.1\r\nConnection: X-Forwarded-For\r\n",
		"conn only":      "Connection: close, x-forwarded-for\r\n",
		"ws":             "Connection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Key: " + sampleNonce + "\r\nSec-WebSocket-Version: 13\r\nX-Forwarded-For: 127.0.0.1\r\n",
		"cert":           "X-Client-Cert: x\r\nX-SSL-Client-Verify: SUCCESS\r\nX-Forwarded-Client-Cert: x\r\n",
		"method overide": "X-HTTP-Method-Override: GET\r\nX-Forwarded-For: 127.0.0.1\r\n",
	}
	for name, hd := range hdrs {
		for _, p := range gatedTargets {
			got := rawAnswer(t, addr, "GET "+p+" HTTP/1.1\r\nHost: 127.0.0.1\r\n"+hd+"\r\n")
			if leaks(got) {
				t.Errorf("%s %s leaks: %.200q", name, p, got)
			}
		}
	}
	// A header that comes as a trailer.
	got := rawAnswer(t, addr, "GET /api/v1/tasks HTTP/1.1\r\nHost: x\r\nTransfer-Encoding: chunked\r\nTrailer: X-Forwarded-For\r\n\r\n0\r\nX-Forwarded-For: 203.0.113.9\r\n\r\n")
	t.Logf("trailer only: leaks=%v %.60q", leaks(got), got)
}

// A LAN client straight at the port, outside, with everything it can write.
func TestRoad_OutsideStaysOutside(t *testing.T) {
	h, f := roadBoard(t, "10.0.0.0/8", "10.9.9.9") // the peer, 127.0.0.1, is outside
	srv := httptest.NewServer(h)
	defer srv.Close()
	addr := srv.Listener.Addr().String()
	hosts := []string{"10.0.0.1", "localhost", "127.0.0.1:20001", ""}
	paths := []string{"/api/v1/tasks", "//api/v1/tasks", "/api//v1/tasks", "/api/../api/v1/tasks", "/x/../api/v1/tasks", "/api/./v1/tasks", "/./api/v1/tasks",
		"/%61pi/v1/tasks", "/api%2fv1/tasks", "/api%2Fv1%2Ftasks", "/api/v1/tasks;x=1", "/api;x/v1/tasks", "/API/v1/tasks", "/api./v1/tasks", "/api/v1/tasks.", "/api/v1/tasks/", "/api/v1/tasks/live",
		"/api/v1/tasks/live/", "/ws", "/ws/", "//ws", "/WS", "/w%73", "/ws;a", "/ws?x", "/./ws", "/ws/.", "/ws%00", "/metrics", "/metrics/", "//metrics", "/%6detrics", "/metrics;x", "/metrics/.", "/health/../metrics", "/health/../api/v1/tasks", "/auth/../api/v1/tasks", "/auth/..%2fapi/v1/tasks", "/auth/%2e%2e/api/v1/tasks",
		"/kanban/api/v1/tasks", "/kanban/ws", "/api/v1/timeline/tasks", "/api/v1/timeline/cards", "/api/v1/stream", "/api/v1/tasks/deleted", "\\api\\v1\\tasks", "/\\api/v1/tasks", "/api/v1/tasks#x", "http://10.0.0.1/api/v1/tasks", "http://10.0.0.1//api/v1/tasks", "http://10.0.0.1/metrics", "http:/metrics", "http:metrics", "http:///ws", "*", "api/v1/tasks", "http://10.0.0.1", "http://x@10.0.0.1/ws"}
	hd := []string{"", "X-Forwarded-For: 10.0.0.1\r\n", "X-Real-IP: 10.0.0.1\r\n", "CF-Connecting-IP: 10.0.0.1\r\n", "X-Forwarded-Host: 10.0.0.1\r\nX-Original-URL: /\r\nX-Rewrite-URL: /\r\n", "X-Forwarded-Prefix: /kanban\r\n"}
	n := 0
	for _, m := range []string{"GET", "HEAD", "POST", "OPTIONS", "CONNECT", "get", "PROPFIND", "TRACE"} {
		for _, p := range paths {
			for i, x := range hd {
				if m != "GET" && i > 1 {
					continue
				}
				host := hosts[n%len(hosts)]
				n++
				got := rawAnswer(t, addr, m+" "+p+" HTTP/1.1\r\nHost: "+host+"\r\nConnection: close\r\n"+x+"\r\n")
				if leaks(got) {
					t.Errorf("%s %s %q leaks: %.200q", m, p, x, got)
				}
			}
		}
	}
	t.Logf("%d requests", n)
	// A credential through an undeclared proxy still works.
	r, _ := http.NewRequest("GET", srv.URL+"/api/v1/tasks", nil)
	r.Header.Set("Authorization", f.Bearer("dashboard-backend", "kanban-app"))
	r.Header.Set("X-Forwarded-For", "203.0.113.9")
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	t.Logf("token through an unknown proxy: %d", resp.StatusCode)
}

func TestRoad_H2(t *testing.T) {
	h, _ := roadBoard(t, "127.0.0.0/8", "10.9.9.9")
	srv := httptest.NewUnstartedServer(h)
	srv.EnableHTTP2 = true
	srv.TLS = &tls.Config{MinVersion: tls.VersionTLS13}
	srv.StartTLS()
	defer srv.Close()
	c := srv.Client()
	c.Timeout = 300 * time.Millisecond
	get := func(p, k, v string) (int, string, string) {
		r, _ := http.NewRequest("GET", srv.URL+p, nil)
		if k != "" {
			r.Header[k] = []string{v}
		}
		resp, err := c.Do(r)
		if err != nil {
			return 0, "", err.Error()
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Proto, string(b)
	}
	for _, p := range gatedTargets {
		if code, proto, b := get(p, "", ""); !leaks(b) || proto != "HTTP/2.0" {
			t.Fatalf("control %s: %d %s %.100q", p, code, proto, b)
		}
		for _, k := range []string{"X-Forwarded-For", "x-forwarded-for", "X_forwarded_for", "Forwarded", "Cf-Ray", "Via", "X-Real-Ip"} {
			for _, v := range []string{"127.0.0.1", "", strings.Repeat("127.0.0.1, ", 9999) + "127.0.0.1"} {
				if code, _, b := get(p, k, v); leaks(b) || code == 200 {
					t.Errorf("h2 %s %s: %d %.100q", p, k, code, b)
				}
			}
		}
	}
}

// Declaring a proxy at the address local programs also have ends their
// anonymous reads: nothing tells them from the proxy (ADR-168, Consequences).
func TestRoad_DeclaredGatewayShutsLocalReaders(t *testing.T) {
	h, _ := roadBoard(t, "127.0.0.0/8", "127.0.0.1")
	r := httptest.NewRequest("GET", "/metrics", nil)
	r.RemoteAddr = "127.0.0.1:1"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("a local scrape with 127.0.0.1 declared: %d, want 401", rec.Code)
	}
}

func TestRoad_TunnelBeforeDeclared(t *testing.T) {
	h, _ := roadBoard(t, "172.16.0.0/12", "172.28.1.9")
	for _, xff := range []string{"203.0.113.9, 172.28.1.1", "172.28.1.1"} {
		for _, p := range []string{"/api/v1/tasks", "/metrics"} {
			r := httptest.NewRequest("GET", p, nil)
			r.RemoteAddr = "172.28.1.9:1"
			r.Header.Set("X-Forwarded-For", xff)
			r.Header.Set("CF-Connecting-IP", "203.0.113.9")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, r)
			if rec.Code == 200 {
				t.Errorf("GET %s, X-Forwarded-For %q, CF-Connecting-IP 203.0.113.9: %d, card in body %v", p, xff, rec.Code, strings.Contains(rec.Body.String(), secretCard))
			}
		}
	}
}
