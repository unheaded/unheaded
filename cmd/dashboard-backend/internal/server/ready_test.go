// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"unheaded/pkg/database"
	"unheaded/pkg/logger"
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
	s.started = true
	t.Setenv("WELL_PASSWORD", "x")
	failed, checks := s.ready(time.Now())
	// The test server's bus (an address, no client) fails beside it.
	if !slices.Contains(failed, "well") || checks["well"] != "down" {
		t.Fatalf("failed %v checks %v", failed, checks)
	}
}

// The restore of 2026-12-22: Postgres was still recovering when the
// dashboard started, one ping failed, and nothing tried again.
func TestTheWellIsWaitedForWhenItDoesNotAnswerAtStart(t *testing.T) {
	s := newTestServer(t)
	s.started = true
	t.Setenv("WELL_PASSWORD", "x")
	if s.persistsHealth() {
		t.Skip("the test server has a Wotan client; the stream would not end")
	}
	var tries atomic.Int32
	s.wellConnect = func(context.Context) (*sql.DB, error) {
		if tries.Add(1) < 3 {
			return nil, errors.New("database ping: pq: the database system is starting up (57P03)")
		}
		return sql.Open("postgres", "host=127.0.0.1 port=1 sslmode=disable") // opens nothing until used
	}
	wellCheck := func() error {
		for _, c := range s.readyChecks() {
			if c.name == "well" {
				return c.run(context.Background())
			}
		}
		t.Fatal("no well check")
		return nil
	}
	if err := wellCheck(); !errors.Is(err, errNotConnected) {
		t.Fatalf("before: %v, want not connected", err)
	}
	done := make(chan struct{})
	go func() {
		s.connectWellLater(context.Background(), time.Millisecond, 4*time.Millisecond)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("still trying after 5 s")
	}
	well := s.well.Load()
	if well == nil || well.bridge == nil || tries.Load() != 3 {
		t.Fatalf("well %v after %d tries, want connected at the third", well, tries.Load())
	}
	t.Cleanup(func() { _ = well.db.Close() })
	if err := wellCheck(); errors.Is(err, errNotConnected) {
		t.Fatal("after: /ready still answers not connected; it must ping the pool")
	}
}

// The wiring: a Well that is configured and does not answer as the server
// is built is marked for the wait, Start's part begins it, and a Well with
// no credentials is left alone (review of 2026-12-22: both lines could be
// deleted with every test green).
func TestAWellThatDoesNotAnswerAtStartIsWaitedForByStart(t *testing.T) {
	real := connectWell
	t.Cleanup(func() { connectWell = real })
	var tries atomic.Int32
	connectWell = func(context.Context) (*sql.DB, error) {
		if tries.Add(1) == 1 {
			return nil, errors.New("database ping: pq: the database system is starting up (57P03)")
		}
		return sql.Open("postgres", "host=127.0.0.1 port=1 sslmode=disable")
	}
	s := newTestServer(t)
	if !s.wellRetry || s.well.Load() != nil {
		t.Fatalf("after a failed connection at start: wellRetry %v, well %v; want marked for the wait", s.wellRetry, s.well.Load())
	}
	s.config.WotanAddr = "" // no stream to keep the goroutine alive
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	first := wellRetryFirst
	wellRetryFirst = time.Millisecond
	defer func() { wellRetryFirst = first }()
	s.startWell(ctx)
	deadline := time.Now().Add(5 * time.Second)
	for s.well.Load() == nil {
		if time.Now().After(deadline) {
			t.Fatal("Start's part never connected the Well that came back")
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Cleanup(func() { _ = s.well.Load().db.Close() })

	connectWell = func(context.Context) (*sql.DB, error) { return nil, database.ErrMissingCredentials }
	if n := newTestServer(t); n.wellRetry {
		t.Fatal("a Well with no credentials is waited for; it is not configured")
	}
}

// Start itself begins the wait (second review: the call could be deleted
// from Start with every test green).
func TestStartWaitsForAWellThatDidNotAnswer(t *testing.T) {
	real, first := connectWell, wellRetryFirst
	t.Cleanup(func() { connectWell, wellRetryFirst = real, first })
	wellRetryFirst = time.Millisecond
	var tries atomic.Int32
	connectWell = func(context.Context) (*sql.DB, error) {
		if tries.Add(1) == 1 {
			return nil, errors.New("database ping: pq: the database system is starting up (57P03)")
		}
		return sql.Open("postgres", "host=127.0.0.1 port=1 sslmode=disable")
	}
	s := newStartedTestServer(t)
	deadline := time.Now().Add(5 * time.Second)
	for s.well.Load() == nil {
		if time.Now().After(deadline) {
			t.Fatal("a started server never connected the Well that came back")
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func TestWaitingForTheWellEndsWithTheServer(t *testing.T) {
	s := newTestServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	var tries atomic.Int32
	s.wellConnect = func(context.Context) (*sql.DB, error) {
		tries.Add(1)
		cancel() // the server stops while this try is under way
		return sql.Open("postgres", "host=127.0.0.1 port=1 sslmode=disable")
	}
	s.connectWellLater(ctx, time.Millisecond, time.Millisecond)
	if s.well.Load() != nil || tries.Load() != 1 {
		t.Fatalf("well %v after %d tries: a connection made during the stop must be closed, not kept", s.well.Load(), tries.Load())
	}
	s.connectWellLater(ctx, time.Millisecond, time.Millisecond) // already stopped: no try at all
	if tries.Load() != 1 {
		t.Fatalf("%d tries after the stop", tries.Load())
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

// A dependency that stays down is logged when it goes down, not at every
// check: since the readiness gauge (pkg/httputil) asks /ready every 15s, a
// line a check was 5,760 lines a day for one dependency (review S12).
func TestReadyLogsADependencyWhenItGoesDown(t *testing.T) {
	var down atomic.Bool
	down.Store(true)
	s := readyServer(t, good("wotan"), readyCheck{"well", func(context.Context) error {
		if down.Load() {
			return errors.New("refused")
		}
		return nil
	}})
	var logged strings.Builder
	s.log = logger.New(&logged)
	lines := func() int { return strings.Count(logged.String(), "not ready") }
	now := time.Now()
	for i := range 5 { // five checks, each past the cache
		if failed, _ := s.ready(now.Add(time.Duration(i) * time.Minute)); !slices.Contains(failed, "well") {
			t.Fatalf("check %d: well is not failing", i)
		}
	}
	if lines() != 1 {
		t.Fatalf("%d lines for a dependency that was down at five checks in a row, want 1:\n%s", lines(), logged.String())
	}
	down.Store(false)
	s.ready(now.Add(10 * time.Minute))
	down.Store(true)
	s.ready(now.Add(11 * time.Minute))
	if lines() != 2 {
		t.Errorf("%d lines after it came back and went down again, want 2:\n%s", lines(), logged.String())
	}
}
