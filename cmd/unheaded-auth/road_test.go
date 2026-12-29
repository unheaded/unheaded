// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"unheaded/pkg/httputil"
)

// The issuer itself, reached through an undeclared proxy.
func TestRoad_IssuerLoginThroughAnUndeclaredProxy(t *testing.T) {
	ts, _ := serve(t, newFixture(t), func(c *issuerConfig) { c.Audiences = []string{"kanban-app"} })
	req, _ := http.NewRequest("POST", ts.URL+"/login", strings.NewReader(`{"username":"dev","password":"correct horse battery","audience":"kanban-app"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("CF-Connecting-IP", "203.0.113.9")
	req.Header.Set("X-Forwarded-For", "203.0.113.9")
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode == 200 {
		t.Errorf("signed in at the issuer: 200, token in body %v", strings.Contains(string(b), "token"))
	} else {
		t.Logf("%d %s", resp.StatusCode, b)
	}
}

// Every step of a sign-in, or of a new key, is refused on such a road, from an
// undeclared peer and from a client of the declared proxy that is a proxy
// itself. A program's own road and the declared proxy's clients are served,
// and so is what signs nobody in.
func TestRoad_IssuerRoutes(t *testing.T) {
	proxies, err := httputil.ParseTrustedProxies("192.0.2.9")
	if err != nil {
		t.Fatal(err)
	}
	_, iss := serve(t, newFixture(t), func(c *issuerConfig) { c.Proxies = proxies })
	h := iss.Handler()
	const refusedBy = "a proxy the host does not know"
	ask := func(method, path, remote string, lines ...string) string {
		r := httptest.NewRequest(method, path, strings.NewReader("{}"))
		r.RemoteAddr = remote
		for i := 0; i < len(lines); i += 2 {
			r.Header.Set(lines[i], lines[i+1])
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if !strings.Contains(rec.Body.String(), refusedBy) {
			return "served"
		}
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s %s: refused with %d, want 403", method, path, rec.Code)
		}
		return "refused"
	}
	for _, route := range []string{
		"POST /login", "POST /login/mfa", "POST /mfa/enrol/begin", "POST /mfa/enrol/finish", "POST /mfa/assert/begin", "POST /mfa/assert/verify",
		"POST /token", "GET /authorize", "POST /authorize/login", "POST /authorize/mfa", "POST /federation/x/start", "GET /federation/x/callback",
	} {
		method, path, _ := strings.Cut(route, " ")
		for _, c := range []struct {
			remote string
			lines  []string
			want   string
		}{
			{"127.0.0.1:1", nil, "served"},
			{"127.0.0.1:1", []string{"CF-Connecting-IP", "203.0.113.9"}, "refused"},
			{"192.0.2.9:1", []string{"X-Forwarded-For", "203.0.113.9"}, "served"},
			{"192.0.2.9:1", []string{"X-Forwarded-For", "203.0.113.9, 127.0.0.1"}, "refused"},
		} {
			if got := ask(method, path, c.remote, c.lines...); got != c.want {
				t.Errorf("%s from %s with %v: %s, want %s", route, c.remote, c.lines, got, c.want)
			}
		}
	}
	for _, route := range []string{"GET /health", "GET /jwks.json", "GET /.well-known/openid-configuration", "POST /federation/x/backchannel-logout", "GET /scim/v2/x/Users"} {
		method, path, _ := strings.Cut(route, " ")
		if got := ask(method, path, "127.0.0.1:1", "CF-Connecting-IP", "203.0.113.9"); got != "served" {
			t.Errorf("%s signs nobody in and was %s", route, got)
		}
	}
}
