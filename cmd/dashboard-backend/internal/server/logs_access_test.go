// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package server

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"unheaded/cmd/dashboard-backend/internal/logs"
	"unheaded/cmd/dashboard-backend/internal/logsource"
)

type oneLine struct{}

func (oneLine) Query(context.Context, logsource.Filter) ([]logsource.Entry, error) {
	return []logsource.Entry{{ID: "1", Timestamp: time.Now(), Service: "unheaded-auth", Level: "info", Message: "login by someone"}}, nil
}
func (oneLine) Services(context.Context, time.Time) ([]string, error) {
	return []string{"unheaded-auth"}, nil
}

// Logs are for an admin and an operator (ADR-164 G4), whichever door is used.
func TestWhoMayReadLogs(t *testing.T) {
	e := newBFFEnv(t, func(c *Config) { c.LogSource = oneLine{} })
	people := map[string]*http.Cookie{}
	for name, role := range map[string]string{"admin": "admin", "operator": "operator", "observer": "observer", "viewer": "viewer"} {
		people[name] = e.login(t, name, role)
	}
	targets := []string{"/api/v1/logs", "/api/v1/logs/", "/api/v1/logs?service=wotan", "/api/v1/logs/services", "/ws/logs?level=loud", "/ws/logs/", "/api/v1/../v1/logs", "//api/v1/logs", "/api/v1/%6cogs"}
	for _, target := range targets {
		for name, want := range map[string]bool{"admin": true, "operator": true, "observer": false, "viewer": false} {
			rec := e.do(http.MethodGet, target, "", nil, people[name])
			if strings.Contains(rec.Body.String(), "login by") && !want {
				t.Errorf("%s read a log line at %s", name, target)
			}
			if !want && rec.Code < 300 {
				t.Errorf("%s at %s: %d", name, target, rec.Code)
			}
			if want && rec.Code == http.StatusForbidden {
				t.Errorf("%s at %s: refused", name, target)
			}
		}
		if rec := e.do(http.MethodGet, target, "", nil); rec.Code < 300 {
			t.Errorf("nobody at %s: %d", target, rec.Code)
		}
	}
	for target, code := range map[string]int{"/api/v1/logs": 200, "/api/v1/logs/services": 200, "/ws/logs?level=loud": 400} {
		if rec := e.do(http.MethodGet, target, "", nil, people["operator"]); rec.Code != code {
			t.Errorf("an operator at %s: %d %s", target, rec.Code, rec.Body)
		}
		if rec := e.do(http.MethodGet, target, "", nil, people["observer"]); rec.Code != http.StatusForbidden {
			t.Errorf("an observer at %s: %d, want 403", target, rec.Code)
		}
		if rec := e.do(http.MethodGet, target, "", nil); rec.Code != http.StatusUnauthorized {
			t.Errorf("nobody at %s: %d, want 401", target, rec.Code)
		}
		svc := map[string]string{"Authorization": e.f.Bearer("unheaded-cli", "dashboard-backend")}
		if rec := e.do(http.MethodGet, target, "", svc); rec.Code != http.StatusForbidden {
			t.Errorf("a service token at %s: %d, want 403", target, rec.Code)
		}
	}
}

// The whole chain (metrics, auth, headers) lets the stream lift its write
// deadline and flush.
func TestTheLogStreamThroughTheWholeChain(t *testing.T) {
	set := logs.DefaultSettings()
	set.TailInterval, set.Keepalive = 50*time.Millisecond, 300*time.Millisecond
	e := newBFFEnv(t, func(c *Config) { c.LogSource, c.LogSettings = oneLine{}, set })
	op := e.login(t, "dev", "operator")
	srv := httptest.NewUnstartedServer(e.h)
	srv.Config.WriteTimeout = time.Second
	srv.Start()
	defer srv.Close()
	defer e.srv.logs.Close()
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/ws/logs", nil)
	req.AddCookie(op)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 200 {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
	start, got := time.Now(), ""
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() && time.Since(start) < 2500*time.Millisecond {
		got += sc.Text() + "\n"
	}
	if time.Since(start) < 2500*time.Millisecond {
		t.Errorf("the stream ended after %s: %v", time.Since(start), sc.Err())
	}
	if !strings.HasPrefix(got, ": open") || !strings.Contains(got, "login by someone") || !strings.Contains(got, ": keepalive") {
		t.Errorf("the stream: %q", got)
	}
}

// A stop does not wait for the live views: it ends them.
func TestShutdownEndsTheLogStreams(t *testing.T) {
	e := newBFFEnv(t, func(c *Config) { c.LogSource = oneLine{} })
	op := e.login(t, "dev", "operator")
	srv := httptest.NewServer(e.h)
	defer srv.Close()
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/ws/logs", nil)
	req.AddCookie(op)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	ended := make(chan struct{})
	go func() { _, _ = io.Copy(io.Discard, resp.Body); close(ended) }()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := e.srv.Shutdown(ctx); err != nil {
		t.Errorf("Shutdown: %v", err)
	}
	select {
	case <-ended:
	case <-time.After(3 * time.Second):
		t.Error("a live view goes on after Shutdown")
		_ = resp.Body.Close()
	}
}
