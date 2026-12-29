// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"unheaded/pkg/auth/authtest"
	"unheaded/pkg/httputil"
	"unheaded/pkg/logger"
)

// accessLines runs what do does and returns the request lines it left, at
// every level.
func accessLines(t *testing.T, buf *bytes.Buffer, do func()) []map[string]any {
	t.Helper()
	buf.Reset()
	do()
	var out []map[string]any
	for l := range strings.Lines(buf.String()) {
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("%q: %v", l, err)
		}
		if m["message"] == "request" {
			out = append(out, m)
		}
	}
	return out
}

func wantLine(t *testing.T, what string, got []map[string]any, want map[string]any) {
	t.Helper()
	if len(got) != 1 {
		t.Errorf("%s: %d lines, want one: %v", what, len(got), got)
		return
	}
	for k, v := range want {
		if got[0][k] != v {
			t.Errorf("%s: %s = %v, want %v", what, k, got[0][k], v)
		}
	}
}

// Every request the board answers has one line, a refused one too: the access
// log was inside auth and the limiter, so a 401 and a 429 left none.
func TestAccessLog_RefusalsHaveALine(t *testing.T) {
	t.Setenv("AUTH_ISSUER_URL", "")
	t.Setenv("RATE_LIMIT_ENABLED", "true")
	f := authtest.New(t, "kanban-app", "dashboard-backend")
	s := NewServer(Config{Port: "0"})
	t.Cleanup(s.cancel)
	var buf bytes.Buffer
	prev := log
	log = logger.New(&buf).SetLevel(logger.DebugLevel)
	t.Cleanup(func() { log = prev })
	cfg := f.Config("kanban-app", "dashboard-backend")
	cfg.AnonymousFrom = []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}
	proxies, err := httputil.ParseTrustedProxies("172.28.1.200")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Proxies = proxies
	h, err := s.buildHandler(cfg)
	if err != nil {
		t.Fatal(err)
	}
	get := func(target, remote string) func() {
		return func() {
			r := httptest.NewRequest(http.MethodGet, target, nil)
			r.RemoteAddr = remote
			if strings.HasPrefix(remote, "172.28.1.200:") {
				r.Header.Set("X-Forwarded-For", "203.0.113.9")
			}
			h.ServeHTTP(httptest.NewRecorder(), r)
		}
	}
	wantLine(t, "a page", accessLines(t, &buf, get("/?token=hunter2", "127.0.0.1:1")), map[string]any{
		"level": "info", "status": 200.0, "status_class": "2xx", "path": "/", "remote_addr": "127.0.0.1:1", "client": "127.0.0.1", "via": "direct"})
	if strings.Contains(buf.String(), "hunter2") {
		t.Errorf("the query is in the log: %s", buf.String())
	}
	wantLine(t, "a probe", accessLines(t, &buf, get("/health", "127.0.0.1:1")), map[string]any{"level": "debug", "status": 200.0})
	refused := accessLines(t, &buf, get("/api/v1/tasks?token=hunter2", "172.28.1.200:1"))
	wantLine(t, "a 401", refused, map[string]any{
		"level": "warn", "status": 401.0, "status_class": "4xx", "remote_addr": "172.28.1.200:1", "client": "203.0.113.9", "via": "trusted"})
	if len(refused) == 1 && refused[0]["request_id"] == nil {
		t.Errorf("a 401 without a request id: %v", refused[0])
	}
	if strings.Contains(buf.String(), "hunter2") {
		t.Errorf("the query is in the log: %s", buf.String())
	}
	for range 40 { // past the burst
		get("/", "192.0.2.1:1")()
	}
	wantLine(t, "a 429", accessLines(t, &buf, get("/", "192.0.2.1:1")), map[string]any{"level": "warn", "status": 429.0, "status_class": "4xx", "client": "192.0.2.1"})
	if n := strings.Count(buf.String(), "\n"); n != 1 {
		t.Errorf("one refused request left %d lines:\n%s", n, buf.String())
	}
}
