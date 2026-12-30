// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.

package main

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"unheaded/pkg/auth"
	"unheaded/pkg/auth/authtest"
	"unheaded/pkg/httputil"
)

// S-IRON-GATE Phase 6 (Steps 179-182, wiki-server): with auth on, no issuer
// (no AUTH_ISSUER_URL) and WIKI_OPEN_READS=true, every read is open; it has no
// write route, and a write is refused for everyone: 401 without a token,
// 403 for any service token (the allowlist is empty). With an issuer the
// pages need a login: TestWikiLogin.
func TestAuthE2E_WikiServer(t *testing.T) {
	t.Setenv("AUTH_ISSUER_URL", "")
	t.Setenv(envOpenReads, "true")
	f := authtest.New(t, "wiki-server", "unheaded-cli")
	ws := setupTestWiki(t)
	cfg := f.Config("wiki-server")
	cfg.ClientCerts = authtest.NetworkAlone(t, "wiki-server") // else /metrics needs a client certificate (ADR-168 D5)
	h, err := wrapAuth(ws, setupMux(ws), cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/health", "/ready", "/metrics", "/wiki/", "/wiki/Home"} {
		if c := authtest.Code(h, http.MethodGet, p, "", ""); !authtest.Authorized(c) {
			t.Errorf("GET %s anonymous: %d, want readable", p, c)
		}
	}
	if c := authtest.Code(h, http.MethodPost, "/wiki/Home", "x", ""); c != http.StatusUnauthorized {
		t.Errorf("POST /wiki/Home anonymous: %d, want 401", c)
	}
	if c := authtest.Code(h, http.MethodPost, "/wiki/Home", "x", f.Bearer("unheaded-cli", "wiki-server")); c != http.StatusForbidden {
		t.Errorf("POST /wiki/Home as unheaded-cli (no caller allowlisted): %d, want 403", c)
	}
	if c := authtest.Code(h, http.MethodPost, "/wiki/Home", "x", f.StrangerBearer("unheaded-cli", "wiki-server")); c != http.StatusUnauthorized {
		t.Errorf("POST /wiki/Home with a key trust.d lacks: %d, want 401", c)
	}
}

// A host that lost the file naming its issuer must not publish the wiki: with
// auth on and no issuer it starts only when told that open reads are meant.
func TestWikiWithoutIssuerRefusesToStart(t *testing.T) {
	t.Setenv("AUTH_ISSUER_URL", "")
	f := authtest.New(t, "wiki-server", "unheaded-cli")
	for value, starts := range map[string]bool{"": false, "false": false, "true": true, "yes": false, "TRUE": false} {
		t.Setenv(envOpenReads, value)
		ws := setupTestWiki(t)
		_, err := wrapAuth(ws, setupMux(ws), f.Config("wiki-server"))
		if (err == nil) != starts {
			t.Errorf("%s=%q: error %v, want start %v", envOpenReads, value, err, starts)
		}
		if err != nil && !strings.Contains(err.Error(), envOpenReads) {
			t.Errorf("%s=%q: %v does not name the setting", envOpenReads, value, err)
		}
	}
}

// With AUTH_ANONYMOUS_FROM set, /metrics needs a credential from outside those
// networks, and from behind a proxy nobody declared wherever it stands
// (ADR-168 D4, D5). Unset, a scrape from anywhere works as before.
func TestWikiMetricsIsSourceGated(t *testing.T) {
	t.Setenv("AUTH_ISSUER_URL", "")
	t.Setenv(envOpenReads, "true")
	f := authtest.New(t, "wiki-server", "unheaded-cli")
	inside := []netip.Prefix{netip.MustParsePrefix("172.16.0.0/12")}
	for _, c := range []struct {
		name      string
		anonymous []netip.Prefix
		target    string
		remote    string
		proxied   bool
		token     bool
		want      int
	}{
		{"inside", inside, "/metrics", "172.17.0.2:1", false, false, http.StatusOK},
		{"outside", inside, "/metrics", "192.168.69.50:1", false, false, http.StatusUnauthorized},
		{"outside with a token", inside, "/metrics", "192.168.69.50:1", false, true, http.StatusOK},
		{"an undeclared proxy inside", inside, "/metrics", "172.17.0.1:1", true, false, http.StatusUnauthorized},
		{"no networks named", nil, "/metrics", "192.168.69.50:1", false, false, http.StatusOK},
		{"no networks named, an undeclared proxy", nil, "/metrics", "172.17.0.1:1", true, false, http.StatusUnauthorized},
		{"the probe stays open", inside, "/health", "192.168.69.50:1", false, false, http.StatusOK},
	} {
		cfg := f.Config("wiki-server", "unheaded-cli")
		cfg.AnonymousFrom = c.anonymous
		cfg.ClientCerts = authtest.NetworkAlone(t, "wiki-server")
		ws := setupTestWiki(t)
		h, err := wrapAuth(ws, setupMux(ws), cfg)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodGet, c.target, nil)
		req.RemoteAddr = c.remote
		if c.proxied {
			req.Header.Set("X-Forwarded-For", "172.17.0.2")
		}
		if c.token {
			req.Header.Set("Authorization", f.Bearer("unheaded-cli", "wiki-server"))
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != c.want {
			t.Errorf("%s: GET %s %d, want %d", c.name, c.target, rec.Code, c.want)
		}
	}
}

// With client certificates required, /metrics opens to a certificate from a
// named network and to nothing else without a credential (ADR-168 D5).
func TestWikiMetricsNeedsACertAndANetwork(t *testing.T) {
	t.Setenv("AUTH_ISSUER_URL", "")
	t.Setenv(envOpenReads, "true")
	f := authtest.New(t, "wiki-server")
	certs := authtest.NewClientCerts(t, "wiki-server", "")
	t.Setenv("HTTP_TRUSTED_PROXIES", authtest.GateProxy)
	cfg := f.Config("wiki-server")
	cfg.AnonymousFrom = []netip.Prefix{netip.MustParsePrefix(authtest.GateNetworks)}
	cfg.ClientCerts = certs.Rule
	var err error
	if cfg.Proxies, err = httputil.ProxiesFromEnv(); err != nil {
		t.Fatal(err)
	}
	ws := setupTestWiki(t)
	h, err := wrapAuth(ws, setupMux(ws), cfg)
	if err != nil {
		t.Fatal(err)
	}
	certs.CheckGate(t, h, http.Header{"X-Forwarded-For": {authtest.GateClient}}, "/metrics")
}

func TestAuthE2E_WikiServerRefusesBadConfig(t *testing.T) {
	t.Setenv("AUTH_ISSUER_URL", "")
	if _, err := wrapAuth(setupTestWiki(t), http.NewServeMux(), auth.ServiceAuthConfig{Enabled: true, ServiceName: "wiki-server"}); err == nil {
		t.Error("auth on with nothing to verify against: no error, want refusal to start")
	}
}
