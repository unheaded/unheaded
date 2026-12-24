// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"unheaded/cmd/zhen-app/internal/agentd"
	"unheaded/cmd/zhen-app/internal/front"
	"unheaded/cmd/zhen-app/internal/gate/gatetest"
	"unheaded/cmd/zhen-app/internal/listen"
)

// asTheFront is a request the page sends, as the front hands it on for an
// operator.
func asTheFront(method, target, body string) *http.Request {
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	r.RequestURI = "" // it may be sent as well
	for k, v := range map[string]string{
		"Origin": "https://localhost", "Cookie": "zhen_csrf=t", "X-Zhen-CSRF": "t", "Content-Type": "application/json",
		front.HeaderUser: "stevie", front.HeaderRoles: "operator", front.HeaderAct: "act.stevie",
	} {
		r.Header.Set(k, v)
	}
	return r.WithContext(listen.NewContext(r.Context(), listen.Request{Scheme: "https", Client: "203.0.113.7", Front: true}))
}

// lockedBuffer is a log two goroutines write to.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// TestAStoppingAppWaitsForWhatRuns: a confirmed runbook runs inside its call.
// One that ends inside the grace ends well; one that does not is cut, and the
// log says whose it was.
func TestAStoppingAppWaitsForWhatRuns(t *testing.T) {
	for name, c := range map[string]struct {
		grace, work time.Duration
		status      int
		says        string
	}{
		"in time":  {20 * time.Second, 300 * time.Millisecond, http.StatusOK, ""},
		"too long": {200 * time.Millisecond, 20 * time.Second, 0, "a runbook among them stops halfway"},
	} {
		entered, hold := make(chan struct{}), make(chan struct{})
		daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			close(entered)
			select {
			case <-hold:
			case <-time.After(c.work):
			}
			_, _ = io.WriteString(w, `{"status":"ok"}`)
		}))
		cfg := mustLoad(t, map[string]string{"ZHEN_AGENTD_URL": daemon.URL, "ZHEN_STOP_GRACE": c.grace.String()})
		var log lockedBuffer
		calls, err := newDaemon(cfg, zerolog.New(&log))
		if err != nil {
			t.Fatal(err)
		}
		app, err := newRoutes(cfg, noWellStore(t, cfg), calls, front.Person, zerolog.New(&log))
		if err != nil {
			t.Fatal(err)
		}
		// This process is the peer and not the front, so the test says it is.
		h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			app.ServeHTTP(w, r.WithContext(listen.NewContext(r.Context(), listen.Request{Scheme: "https", Client: "203.0.113.7", Front: true})))
		})
		socket := filepath.Join(rundir(t), "app.sock")
		ln, err := listen.Bind(socket)
		if err != nil {
			t.Fatal(err)
		}
		ctx, stop := context.WithCancel(t.Context())
		served := make(chan error, 1)
		go func() { served <- serve(ctx, cfg, ln, newServer(cfg, h, zerolog.New(&log)), calls, zerolog.New(&log)) }()
		status := make(chan int, 1)
		go func() {
			hc := client(socket)
			resp, err := hc.Do(asTheFront(http.MethodPost, "http://localhost/api/v1/agent/confirm", `{"token":"canary-token"}`))
			if err != nil {
				status <- 0
				return
			}
			_ = resp.Body.Close()
			status <- resp.StatusCode
		}()
		<-entered
		began := time.Now()
		stop()
		if err := <-served; err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if took := time.Since(began); took > 10*time.Second || took < min(c.grace, c.work)/2 {
			t.Errorf("%s: stopped after %s", name, took)
		}
		if got := <-status; got != c.status {
			t.Errorf("%s: the person got %d, want %d", name, got, c.status)
		}
		lines := log.String()
		if !strings.Contains(lines, "stopping once these calls") || !strings.Contains(lines, "confirm for stevie, ") || strings.Contains(lines, "canary") {
			t.Errorf("%s: log %s", name, lines)
		}
		if cut := strings.Contains(lines, "are cut"); cut != (c.says != "") || !strings.Contains(lines, c.says) {
			t.Errorf("%s: log %s", name, lines)
		}
		close(hold)
		daemon.Close()
	}
}

// TestAClosedTabDropsNoStopAndNoChange: the front names a person only while
// their request lasts, and an emergency stop that the daemon's rate limit
// refuses, or a change that waits its turn, is sent after that. A question
// nobody waits for is not.
func TestAClosedTabDropsNoStopAndNoChange(t *testing.T) {
	var closed atomic.Bool
	refused, took := make(chan struct{}, 64), make(chan string, 64)
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if r.Method != http.MethodPost {
			_, _ = io.WriteString(w, `{}`)
			return
		}
		if r.URL.Path == "/api/v1/scheduler/pause" && !closed.Load() {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"error":"rate limit exceeded"}`)
			refused <- struct{}{}
			return
		}
		took <- r.URL.Path + " " + r.Header.Get("Authorization")
		_, _ = io.WriteString(w, `{"status":"ok"}`)
	}))
	t.Cleanup(daemon.Close)
	var log lockedBuffer
	cfg := mustLoad(t, map[string]string{"ZHEN_AGENTD_URL": daemon.URL, "VOR_URL": "http://127.0.0.1:1", "ZHEN_INFERENCE_URL": "http://127.0.0.1:1", "ZHEN_CALLS_PER_SECOND": "1"})
	h, err := newHandler(cfg, noWellStore(t, cfg), front.Person, zerolog.New(&log))
	if err != nil {
		t.Fatal(err)
	}
	send := func(ctx context.Context, target, body string) {
		h.ServeHTTP(httptest.NewRecorder(), asTheFront(http.MethodPost, "http://localhost"+target, body).WithContext(
			listen.NewContext(ctx, listen.Request{Scheme: "https", Client: "203.0.113.7", Front: true})))
	}
	heard := func() string { // every call is over when it is asked
		select {
		case got := <-took:
			return got
		default:
			return "nothing"
		}
	}
	var tabs sync.WaitGroup
	tabs.Go(func() {
		ctx, closeTab := context.WithCancel(t.Context())
		go func() { <-refused; closed.Store(true); closeTab() }()
		send(ctx, "/api/v1/query", `{"question":"emergency stop"}`)
	})
	tabs.Wait()
	if got := heard(); got != "/api/v1/scheduler/pause Bearer act.stevie" {
		t.Errorf("after the tab was closed the daemon got %q", got)
	}
	for range 2 { // the turns there are at once
		send(t.Context(), "/api/v1/agent/confirm", `{"token":"a"}`)
		heard()
	}
	for target, body := range map[string]string{"/api/v1/kanban/create": `{"task":{"id":"c"}}`, "/api/v1/query": `{"question":"what is wotan"}`} {
		tabs.Go(func() {
			ctx, closeTab := context.WithTimeout(t.Context(), 100*time.Millisecond)
			defer closeTab()
			send(ctx, target, body)
		})
	}
	tabs.Wait()
	if len(took) != 1 {
		t.Fatalf("%d calls were made for closed tabs, want the change alone: %s", len(took), log.String())
	}
	if got := heard(); got != "/api/v1/tool/exec Bearer act.stevie" {
		t.Errorf("a change that waited its turn: the daemon got %q", got)
	}
}

// TestTheGraceFitsTheUnit: systemd kills the app at TimeoutStopSec, and what
// is killed logs nothing.
func TestTheGraceFitsTheUnit(t *testing.T) {
	unit, err := os.ReadFile("../../deploy/systemd/unheaded-zhen-app.service")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^TimeoutStopSec=(\S+)$`).FindSubmatch(unit)
	if m == nil {
		t.Fatal("the unit has no TimeoutStopSec")
	}
	limit, err := time.ParseDuration(string(m[1]))
	if err != nil {
		t.Fatal(err)
	}
	if grace := mustLoad(t, nil).StopGrace; grace > limit-time.Second || grace < limit/2 {
		t.Errorf("the grace is %s and the unit's limit %s", grace, limit)
	}
}

// TestTheLimitsAreWired: each call into the daemon ends at its own setting,
// with every other one long, and calls are bounded by theirs.
func TestTheLimitsAreWired(t *testing.T) {
	hold := make(chan struct{})
	daemon := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-hold }))
	t.Cleanup(daemon.Close)
	t.Cleanup(func() { close(hold) })
	ask := func(settings map[string]string, target, body string) *httptest.ResponseRecorder {
		settings["ZHEN_AGENTD_URL"], settings["VOR_URL"], settings["ZHEN_INFERENCE_URL"] = daemon.URL, "http://127.0.0.1:1", "http://127.0.0.1:1"
		cfg := mustLoad(t, settings)
		h, err := newHandler(cfg, noWellStore(t, cfg), front.Person, zerolog.Nop())
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, asTheFront(http.MethodPost, "http://localhost"+target, body))
		return w
	}
	for key, c := range map[string]struct{ target, body string }{
		"ZHEN_RUNBOOK_TIMEOUT":   {"/api/v1/agent/confirm", `{"token":"t"}`},
		"ZHEN_ASK_TIMEOUT":       {"/api/v1/query", `{"question":"wotan"}`},
		"ZHEN_SCHEDULER_TIMEOUT": {"/api/v1/query", `{"question":"emergency stop"}`},
	} {
		began := time.Now()
		w := ask(map[string]string{key: "150ms"}, c.target, c.body)
		if took := time.Since(began); took < 150*time.Millisecond || took > 1900*time.Millisecond {
			t.Errorf("%s: %d after %s", key, w.Code, took)
		}
	}
}

// TestTheCallsAreCountedByTheirSettings: how many at once in all, how many of
// them for one person, and how many a second.
func TestTheCallsAreCountedByTheirSettings(t *testing.T) {
	entered, hold := make(chan struct{}, 9), make(chan struct{})
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		entered <- struct{}{}
		<-hold
		_, _ = io.WriteString(w, `{"status":"ok"}`)
	}))
	t.Cleanup(daemon.Close)
	letGo := sync.OnceFunc(func() { close(hold) })
	t.Cleanup(letGo)
	cfg := mustLoad(t, map[string]string{"ZHEN_AGENTD_URL": daemon.URL, "ZHEN_MAX_CALLS": "3", "ZHEN_MAX_CALLS_PER_PERSON": "2", "ZHEN_CALLS_PER_SECOND": "1"})
	c, err := newDaemon(cfg, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	who := func(name string) gatetest.Person { return gatetest.Person{Name: name} }
	var ended sync.WaitGroup
	began := time.Now()
	for _, name := range []string{"olga", "olga", "ann"} { // two at once, and the third after a second
		ended.Go(func() { _, _ = c.Confirm(t.Context(), who(name), "t") })
		<-entered
	}
	if took := time.Since(began); took < 800*time.Millisecond || took > 10*time.Second {
		t.Errorf("three calls at one a second were sent in %s", took)
	}
	if _, err := c.Confirm(t.Context(), who("olga"), "t"); !errors.Is(err, agentd.ErrPersonFull) {
		t.Errorf("a third of one person: %v", err)
	}
	if _, err := c.Confirm(t.Context(), who("eve"), "t"); !errors.Is(err, agentd.ErrFull) {
		t.Errorf("a fourth: %v", err)
	}
	letGo()
	ended.Wait()
}
