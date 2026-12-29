// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"unheaded/pkg/auth/authtest"
	"unheaded/pkg/bff/bfftest"
	"unheaded/pkg/logger"
)

// logBuffer is written by the server's own goroutines too.
type logBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

// requests returns the request lines so far and forgets them.
func (l *logBuffer) requests(t *testing.T) []map[string]any {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []map[string]any
	for line := range strings.Lines(l.b.String()) {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("%q: %v", line, err)
		}
		if m["message"] == "request" {
			out = append(out, m)
		}
	}
	l.b.Reset()
	return out
}

// The dashboard wrote no line about a request. Every one has one now, a
// refused one too, and none says what was in the query.
func TestAccessLog(t *testing.T) {
	is := bfftest.NewIssuer(t, "unheaded", "dashboard-backend")
	f := authtest.New(t, "dashboard-backend", "unheaded-cli")
	for k, v := range map[string]string{
		"AUTH_ENABLED": "true", "AUTH_TRUST_DIR": f.Trust, "AUTH_KEY_FILE": filepath.Join(f.Keys, "dashboard-backend.key"),
		"AUTH_ALLOW_CALLERS": "unheaded-cli", "AUTH_ISSUER_URL": is.URL,
		"AUTH_ANONYMOUS_FROM": "127.0.0.0/8", "HTTP_TRUSTED_PROXIES": "172.28.1.200",
	} {
		t.Setenv(k, v)
	}
	config := testConfig()
	config.WotanAddr = "localhost:19999"
	config.ComplianceRoot = t.TempDir()
	var buf logBuffer
	srv, err := NewServer(config, logger.New(&buf).SetLevel(logger.DebugLevel))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	})
	login := httptest.NewRequest(http.MethodPost, "/auth/login", strings.NewReader(`{"username":"stevie","password":"`+is.AddUser(t, "stevie", "operator")+`"}`))
	login.Header.Set("Content-Type", "application/json")
	login.Header.Set("X-Requested-With", "unheaded")
	in := httptest.NewRecorder()
	srv.httpServer.Handler.ServeHTTP(in, login)
	cookies := in.Result().Cookies()
	if in.Code != http.StatusOK || len(cookies) == 0 {
		t.Fatalf("login: %d %s", in.Code, in.Body)
	}
	for _, c := range []struct {
		target, remote string
		want           map[string]any
	}{
		{"/auth/me?token=hunter2", "172.28.1.200:1", map[string]any{"level": "warn", "status": 401.0, "status_class": "4xx",
			"path": "/auth/me", "remote_addr": "172.28.1.200:1", "client": "203.0.113.9", "via": "trusted"}},
		{"/health", "127.0.0.1:1", map[string]any{"level": "debug", "status": 200.0, "status_class": "2xx"}},
		{"/metrics", "192.0.2.1:1", map[string]any{"level": "warn", "status": 401.0, "status_class": "4xx", "client": "192.0.2.1", "via": "direct"}},
		{"/auth/auth.js", "127.0.0.1:1", map[string]any{"level": "debug", "status": 200.0}},
		{"/js/none.js", "127.0.0.1:1", map[string]any{"level": "warn", "status": 404.0}},
		{"/api/v1/topology", "127.0.0.1:1", map[string]any{"level": "info", "status": 200.0, "status_class": "2xx", "client": "127.0.0.1", "via": "direct"}},
	} {
		buf.requests(t)
		r := httptest.NewRequest(http.MethodGet, c.target, nil)
		r.RemoteAddr = c.remote
		if strings.HasPrefix(c.remote, "172.28.1.200:") {
			r.Header.Set("X-Forwarded-For", "203.0.113.9")
		}
		if c.target == "/api/v1/topology" {
			for _, c := range cookies {
				r.AddCookie(c)
			}
		}
		srv.httpServer.Handler.ServeHTTP(httptest.NewRecorder(), r)
		got := buf.requests(t)
		if len(got) != 1 {
			t.Errorf("%s: %d lines, want one: %v", c.target, len(got), got)
			continue
		}
		for k, v := range c.want {
			if got[0][k] != v {
				t.Errorf("%s: %s = %v, want %v", c.target, k, got[0][k], v)
			}
		}
		if raw, _ := json.Marshal(got[0]); strings.Contains(string(raw), "hunter2") {
			t.Errorf("%s: the query is in the line: %s", c.target, raw)
		}
	}
}
