// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	svchttp "unheaded/pkg/httputil"
)

// No issuer at the front: the app signs people in, and the front has taken
// away the sign of the proxy before the app sees it.
func TestRoad_AppLoginThroughAnUndeclaredProxy(t *testing.T) {
	app := startApp(t, 0o600)
	f := startFront(t, app.socket, nil)
	req, _ := http.NewRequest("POST", "https://"+strings.Replace(f.addr, "127.0.0.1", "localhost", 1)+"/auth/login", strings.NewReader(`{"username":"u","password":"p"}`))
	req.Header.Set("CF-Connecting-IP", "203.0.113.9")
	req.Header.Set("X-Forwarded-For", "203.0.113.9")
	req.Header.Set("Content-Type", "application/json")
	resp, err := f.client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		s := app.last(t)
		t.Errorf("the sign-in reached the app: %d, app saw %s %s body %q headers %v", resp.StatusCode, s.Method, s.Path, s.Body, s.Header)
	}
}

// However the path is spelled, and whatever the method; a read and a logout
// still reach the app.
func TestRoad_AppLoginSpellings(t *testing.T) {
	for _, c := range []struct {
		method, path, remote, forwarded string
		want                            int
	}{
		{"POST", "/auth/login", "127.0.0.1:1", "203.0.113.9", http.StatusForbidden},
		{"POST", "//auth/login", "127.0.0.1:1", "203.0.113.9", http.StatusForbidden},
		{"PUT", "/x/../auth/login/", "127.0.0.1:1", "203.0.113.9", http.StatusForbidden},
		{"POST", "/%61uth/login", "127.0.0.1:1", "203.0.113.9", http.StatusForbidden},
		{"POST", "/auth/login", "192.0.2.9:1", "203.0.113.9, 127.0.0.1", http.StatusForbidden},
		{"POST", "/auth/login", "192.0.2.9:1", "203.0.113.9", http.StatusTeapot},
		{"POST", "/auth/login", "127.0.0.1:1", "", http.StatusTeapot},
		{"POST", "/auth/logout", "127.0.0.1:1", "203.0.113.9", http.StatusTeapot},
		{"GET", "/auth/me", "127.0.0.1:1", "203.0.113.9", http.StatusTeapot},
	} {
		app := startApp(t, 0o600)
		f := newFront(config{socket: app.socket, timeout: 2 * time.Second, maxBody: defaultMaxBody, maxConns: defaultMaxConns}, zerolog.Nop())
		var err error
		if f.proxies, err = svchttp.ParseTrustedProxies("192.0.2.9"); err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(c.method, c.path, strings.NewReader("{}"))
		r.RemoteAddr = c.remote
		if c.forwarded != "" {
			r.Header.Set("X-Forwarded-For", c.forwarded)
		}
		rec := httptest.NewRecorder()
		f.handler().ServeHTTP(rec, r)
		if rec.Code != c.want {
			t.Errorf("%s %s from %s for %q: %d, want %d", c.method, c.path, c.remote, c.forwarded, rec.Code, c.want)
		}
	}
}
