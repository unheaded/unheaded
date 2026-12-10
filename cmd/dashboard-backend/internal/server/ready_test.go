// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func readyServer(t *testing.T, checks ...readyCheck) *Server {
	t.Helper()
	s := newTestServer(t)
	s.started = true
	s.readyState.list = func() []readyCheck { return checks }
	return s
}

func getReady(t *testing.T, s *Server) (int, map[string]any, string) {
	t.Helper()
	w := httptest.NewRecorder()
	s.handleReady(w, httptest.NewRequest(http.MethodGet, "/ready", nil))
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("body %q: %v", w.Body.String(), err)
	}
	return w.Code, body, w.Body.String()
}

func good(name string) readyCheck {
	return readyCheck{name, func(context.Context) error { return nil }}
}

func bad(name, msg string) readyCheck {
	return readyCheck{name, func(context.Context) error { return errors.New(msg) }}
}

func TestReadyNamesTheFailingDependency(t *testing.T) {
	s := readyServer(t, good("wotan"), bad("well", "pq: password authentication failed for user secret"), good("victoriametrics"))
	code, body, raw := getReady(t, s)
	if code != http.StatusServiceUnavailable {
		t.Fatalf("status %d, want 503", code)
	}
	if f, _ := body["failed"].([]any); len(f) != 1 || f[0] != "well" {
		t.Fatalf("failed = %v", body["failed"])
	}
	checks, _ := body["checks"].(map[string]any)
	if checks["well"] != "down" || checks["wotan"] != "ok" || checks["victoriametrics"] != "ok" {
		t.Fatalf("checks = %v", checks)
	}
	if strings.Contains(raw, "password") || strings.Contains(raw, "secret") {
		t.Fatalf("the error text reached the caller: %s", raw)
	}
}

func TestReadyAllGood(t *testing.T) {
	code, body, _ := getReady(t, readyServer(t, good("well"), good("wotan")))
	if code != http.StatusOK || body["status"] != "ready" {
		t.Fatalf("%d %v", code, body)
	}
}

func TestReadyIgnoresARecoveryOnlyUntilTheCacheEnds(t *testing.T) {
	var down atomic.Bool
	down.Store(true)
	s := readyServer(t, readyCheck{"well", func(context.Context) error {
		if down.Load() {
			return errors.New("down")
		}
		return nil
	}})
	now := time.Now()
	if failed, _ := s.ready(now); len(failed) != 1 {
		t.Fatal("not failing")
	}
	down.Store(false)
	if failed, _ := s.ready(now.Add(time.Second)); len(failed) != 1 {
		t.Fatal("the cached answer was dropped early")
	}
	if failed, _ := s.ready(time.Now().Add(6 * time.Second)); len(failed) != 0 {
		t.Fatal("still failing after the cache ended")
	}
}

func TestReadyAsksOncePerCachePeriodUnderLoad(t *testing.T) {
	var n atomic.Int32
	s := readyServer(t, readyCheck{"well", func(context.Context) error {
		n.Add(1)
		return nil
	}})
	var wg sync.WaitGroup
	for range 200 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.handleReady(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/ready", nil))
		}()
	}
	wg.Wait()
	if got := n.Load(); got != 1 {
		t.Fatalf("the dependency was asked %d times, want 1", got)
	}
}

func TestReadyEndsWhenADependencyHangs(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	s := readyServer(t, readyCheck{"well", func(context.Context) error {
		<-release // ignores its context
		return nil
	}})
	s.config.ReadyTimeout = 50 * time.Millisecond
	start := time.Now()
	code, body, _ := getReady(t, s)
	if code != http.StatusServiceUnavailable || time.Since(start) > 2*time.Second {
		t.Fatalf("status %d after %s", code, time.Since(start))
	}
	if f, _ := body["failed"].([]any); len(f) != 1 || f[0] != "well" {
		t.Fatalf("failed = %v", body["failed"])
	}
}

func TestReadyWithAWellConfiguredButNotConnected(t *testing.T) {
	s := newTestServer(t)
	s.started, s.wellDB = true, nil
	t.Setenv("WELL_PASSWORD", "x")
	failed, checks := s.ready(time.Now())
	if len(failed) != 1 || failed[0] != "well" || checks["well"] != "down" {
		t.Fatalf("failed %v checks %v", failed, checks)
	}
}

func TestHealthStaysUpWhenADependencyIsDown(t *testing.T) {
	s := readyServer(t, bad("well", "down"))
	w := httptest.NewRecorder()
	s.handleHealth(w, httptest.NewRequest(http.MethodGet, "/health", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("/health = %d", w.Code)
	}
}
