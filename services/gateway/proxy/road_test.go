// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package proxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"

	"unheaded/pkg/auth"
	"unheaded/pkg/auth/authtest"
	"unheaded/services/gateway/config"

	phu "unheaded/pkg/httputil"
)

// visitor -> undeclared tunnel client on this host -> the repo's own gateway,
// declared -> a service's source gate. Real sockets all the way.
func TestRoad_TunnelInFrontOfTheDeclaredGateway(t *testing.T) {
	f := authtest.New(t, "svc")
	cfg := f.Config("svc")
	cfg.AnonymousFrom = []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}
	p, err := phu.ParseTrustedProxies("127.0.0.9") // the gateway's own address
	if err != nil {
		t.Fatal(err)
	}
	cfg.Proxies = p
	routes := auth.ServiceRoutes{OpenReads: []string{"/"}, SourceGated: []string{"/api"}, AnonymousFrom: cfg.AnonymousFrom, Proxies: p}
	h, err := auth.NewServiceHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "BOARD") }), cfg, routes)
	if err != nil {
		t.Fatal(err)
	}
	var seen http.Header
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Clone()
		r.RemoteAddr = "127.0.0.9:4000" // where the declared gateway connects from
		h.ServeHTTP(w, r)
	}))
	defer backend.Close()
	gw := NewReverseProxy(&config.RouteConfig{Name: "ip", Timeout: 5 * time.Second}, testLogger(), nil,
		NewRoundRobinLoadBalancer([]string{backend.URL}, testLogger()), nil)
	defer gw.Close()
	front := httptest.NewServer(gw)
	defer front.Close()

	// What a tunnel client sends for a visitor.
	req, _ := http.NewRequest(http.MethodGet, front.URL+"/api/v1/tasks", nil)
	req.Header.Set("CF-Connecting-IP", "203.0.113.9")
	req.Header.Set("X-Forwarded-For", "203.0.113.9")
	req.Header.Set("Cdn-Loop", "cloudflare")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	t.Logf("service saw %v", seen)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("a visitor through an undeclared tunnel reads the board: %d %q", resp.StatusCode, b)
	}
}
