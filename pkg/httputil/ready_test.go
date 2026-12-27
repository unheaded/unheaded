// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package httputil

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"unheaded/pkg/metrics"
)

// Run with -count=1: the default registry keeps a service's series for the
// life of the process.

const (
	readySeries   = "unheaded_service_ready{"
	checkedSeries = "unheaded_service_ready_checked_timestamp_seconds{"
)

// eventually polls cond for up to half a minute.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("not within 30s: %s", what)
}

// readyValue is the readiness sample of svc on the default registry: "1",
// "0", or "" when the series is absent.
func readyValue(t *testing.T, svc string) string {
	t.Helper()
	for line := range strings.SplitSeq(scrapeService(t, svc), "\n") {
		if strings.HasPrefix(line, readySeries) {
			return line[strings.LastIndexByte(line, ' ')+1:]
		}
	}
	return ""
}

// fastReady builds a service's metrics and gives its check an interval and a
// timeout shorter than the settings allow (a second is their floor), before
// anything is served.
func fastReady(t *testing.T, svc, interval, timeout string) *ServiceMetrics {
	t.Helper()
	m := NewServiceMetrics(svc)
	var err error
	if m.ready.interval, err = time.ParseDuration(interval); err != nil {
		t.Fatal(err)
	}
	if m.ready.timeout, err = time.ParseDuration(timeout); err != nil {
		t.Fatal(err)
	}
	return m
}

// get sends one request through h, as a client would.
func get(h http.Handler, path string) int {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec.Code
}

// Step 71.1: the gauge is what GET /ready says, with the time it was asked.
// A service that calls Instrument changes nothing of its own to get it.
func TestReady_GaugeFollowsReady(t *testing.T) {
	for _, pattern := range []string{"/ready", "GET /ready"} {
		svc := "t_ready_follows_" + strings.ToLower(strings.TrimSuffix(strings.Fields(pattern)[0], "/ready"))
		t.Run(pattern, func(t *testing.T) {
			m := fastReady(t, svc, "20ms", "1s")
			var status atomic.Int64
			status.Store(http.StatusOK)
			mux := http.NewServeMux()
			mux.HandleFunc(pattern, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(int(status.Load())) })
			mux.HandleFunc("/health", func(http.ResponseWriter, *http.Request) {})
			h := m.Instrument(mux, mux)
			get(h, "/health")

			eventually(t, "ready 1", func() bool { return readyValue(t, svc) == "1" })
			out := scrapeService(t, svc)
			var checked string
			for line := range strings.SplitSeq(out, "\n") {
				if strings.HasPrefix(line, checkedSeries) {
					checked = line
				}
			}
			if checked == "" {
				t.Fatalf("no checked-at series beside the gauge:\n%s", out)
			}
			at, err := strconv.ParseFloat(checked[strings.LastIndexByte(checked, ' ')+1:], 64)
			if err != nil || time.Since(time.Unix(int64(at), 0)) > time.Minute || at > float64(time.Now().Unix()+1) {
				t.Errorf("checked-at is not now: %s", checked)
			}

			status.Store(http.StatusServiceUnavailable)
			eventually(t, "ready 0 after a 503", func() bool { return readyValue(t, svc) == "0" })
			status.Store(http.StatusOK)
			eventually(t, "ready 1 when the dependency is back", func() bool { return readyValue(t, svc) == "1" })
		})
	}
}

// Only 200 is ready: a redirect, a 204 or a 404 is not what /ready promises.
func TestReady_OnlyOKIsReady(t *testing.T) {
	for _, code := range []int{http.StatusNoContent, http.StatusFound, http.StatusNotFound, http.StatusInternalServerError} {
		mux := http.NewServeMux()
		mux.HandleFunc("/ready", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) })
		if ready, known := MuxReady(mux)(context.Background()); ready || !known {
			t.Errorf("status %d: ready=%v known=%v, want not ready and known", code, ready, known)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/ready", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }) // no WriteHeader
	if ready, known := MuxReady(mux)(context.Background()); !ready || !known {
		t.Errorf("a body with no status line: ready=%v known=%v, want ready", ready, known)
	}
	// As on a connection, the first status stands: a body is a 200, and a
	// second WriteHeader changes nothing.
	mux = http.NewServeMux()
	mux.HandleFunc("/ready", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	if ready, _ := MuxReady(mux)(context.Background()); !ready {
		t.Error("a body, then WriteHeader(503): not ready; on a connection that answer is a 200")
	}
	mux = http.NewServeMux()
	mux.HandleFunc("/ready", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		w.WriteHeader(http.StatusOK)
	})
	if ready, _ := MuxReady(mux)(context.Background()); ready {
		t.Error("WriteHeader(503), then WriteHeader(200): ready; on a connection that answer is a 503")
	}
}

// Step 71.2: the interval is a setting, 15s when unset. One that is no
// duration, or outside its bounds, is refused and never replaced by the
// default. The bounds: under a second is load, not knowledge; over two
// minutes (a minute for the timeout) a healthy service's verdict could be
// older than the five minutes its rule allows (6h for 6s was taken once).
func TestReady_Settings(t *testing.T) {
	for _, tc := range []struct {
		interval, timeout string
		wantI, wantT      time.Duration
		bad               string
	}{
		{"", "", 15 * time.Second, 5 * time.Second, ""},
		{"30s", "2s", 30 * time.Second, 2 * time.Second, ""},
		{" 1m ", "", time.Minute, 5 * time.Second, ""},
		{"1s", "1s", time.Second, time.Second, ""},
		{"2m", "1m", 2 * time.Minute, time.Minute, ""},
		{"0", "", 0, 0, EnvReadyCheckInterval},
		{"0s", "", 0, 0, EnvReadyCheckInterval},
		{"-15s", "", 0, 0, EnvReadyCheckInterval},
		{"15", "", 0, 0, EnvReadyCheckInterval},
		{"soon", "", 0, 0, EnvReadyCheckInterval},
		{"999ms", "", 0, 0, EnvReadyCheckInterval},
		{"2m1s", "", 0, 0, EnvReadyCheckInterval},
		{"6h", "", 0, 0, EnvReadyCheckInterval},
		{"", "0", 0, 0, EnvReadyCheckTimeout},
		{"", "-1s", 0, 0, EnvReadyCheckTimeout},
		{"", "never", 0, 0, EnvReadyCheckTimeout},
		{"", "500ms", 0, 0, EnvReadyCheckTimeout},
		{"", "61s", 0, 0, EnvReadyCheckTimeout},
	} {
		t.Setenv(EnvReadyCheckInterval, tc.interval)
		t.Setenv(EnvReadyCheckTimeout, tc.timeout)
		i, to, err := readyCheckSettings()
		if tc.bad == "" {
			if err != nil || i != tc.wantI || to != tc.wantT {
				t.Errorf("interval %q timeout %q: %v %v %v, want %v %v", tc.interval, tc.timeout, i, to, err, tc.wantI, tc.wantT)
			}
			continue
		}
		value := strings.TrimSpace(tc.interval + tc.timeout)
		if err == nil || !strings.Contains(err.Error(), tc.bad+"="+strconv.Quote(value)) {
			t.Errorf("interval %q timeout %q: err %v, want one naming %s and its value", tc.interval, tc.timeout, err, tc.bad)
		}
		if _, err := NewReadiness("t_ready_settings", metrics.NewRegistry()); err == nil {
			t.Errorf("interval %q timeout %q: NewReadiness took it", tc.interval, tc.timeout)
		}
	}
}

// swapRefuse puts a recorder in place of the refusal for one test.
func swapRefuse(t *testing.T) *[]string {
	t.Helper()
	var got []string
	prev := refuseStart
	refuseStart = func(service string, err error) { got = append(got, service+": "+err.Error()) }
	t.Cleanup(func() { refuseStart = prev })
	return &got
}

// ... and for a service behind the shared middleware "refused" is at start,
// through one function, with the service, the variable and its value: never
// a panic, never a default.
func TestReady_BadSettingIsRefusedAtStart(t *testing.T) {
	got := swapRefuse(t)
	t.Setenv(EnvReadyCheckInterval, "0")
	m := NewServiceMetrics("t_ready_refused")
	if len(*got) != 1 || !strings.Contains((*got)[0], `t_ready_refused: READY_CHECK_INTERVAL="0"`) {
		t.Fatalf("refusals: %q, want one naming the service, the variable and its value", *got)
	}
	// The stand-in returns, as the real one never does: nothing may be half built.
	mux := http.NewServeMux()
	mux.HandleFunc("/ready", func(http.ResponseWriter, *http.Request) {})
	if code := get(m.Instrument(mux, mux), "/ready"); code != http.StatusOK {
		t.Errorf("the handler of a refused service answers %d", code)
	}

	*got = nil
	t.Setenv(EnvReadyCheckInterval, "")
	t.Setenv(EnvReadyCheckTimeout, "2h")
	RequireReadySettings("t_ready_early")
	if len(*got) != 1 || !strings.Contains((*got)[0], `t_ready_early: READY_CHECK_TIMEOUT="2h"`) {
		t.Errorf("RequireReadySettings: %q", *got)
	}
	*got = nil
	t.Setenv(EnvReadyCheckTimeout, "3s")
	RequireReadySettings("t_ready_early")
	NewServiceMetrics("t_ready_taken")
	if len(*got) != 0 {
		t.Errorf("good settings were refused: %q", *got)
	}
}

// The refusal itself, in a process of its own: one line on stderr, status 1,
// nothing served and no goroutine dump.
func TestReady_RefusalIsOneLineAndStatusOne(t *testing.T) {
	if os.Getenv("READY_REFUSAL_CHILD") == "1" {
		NewServiceMetrics("t_child")
		fmt.Println("served")
		os.Exit(0)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestReady_RefusalIsOneLineAndStatusOne$")
	cmd.Env = append(os.Environ(), "READY_REFUSAL_CHILD=1", EnvReadyCheckInterval+"=6h")
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("exit = %v, want status 1; stderr: %s", err, stderr.String())
	}
	want := `t_child: READY_CHECK_INTERVAL="6h": want a duration from 1s to 2m, such as 15s; refusing to start` + "\n"
	if stderr.String() != want {
		t.Errorf("stderr %q, want the one line %q", stderr.String(), want)
	}
	if strings.Contains(stdout.String(), "served") {
		t.Error("the program went on after the refusal")
	}
}

// Step 71.2: the check runs on its own ticker, in process: no listener
// exists in this test, and nothing asks between the ticks.
func TestReady_OwnTickerNoSocket(t *testing.T) {
	svc := "t_ready_ticker"
	m := fastReady(t, svc, "20ms", "1s")
	var asked atomic.Int64
	var remote atomic.Value
	mux := http.NewServeMux()
	mux.HandleFunc("/ready", func(_ http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		remote.Store(r.RemoteAddr + " " + r.Method + " " + r.URL.Path)
	})
	mux.HandleFunc("/health", func(http.ResponseWriter, *http.Request) {})
	h := m.Instrument(mux, mux)

	// Nothing is asked before the service has served anything: main may still
	// be building what the handler reads.
	time.Sleep(100 * time.Millisecond)
	if n := asked.Load(); n != 0 {
		t.Fatalf("/ready was asked %d times before the first request was served", n)
	}

	get(h, "/health")
	eventually(t, "three checks with one request served", func() bool { return asked.Load() >= 3 })
	if got := remote.Load().(string); got != "127.0.0.1:0 GET /ready" {
		t.Errorf("the check's request is %q, want a loopback GET /ready", got)
	}
}

// The first check waits one interval after the first request: a test, or a
// main, that serves one request and goes on building is not asked at once.
func TestReady_FirstCheckWaitsOneInterval(t *testing.T) {
	svc := "t_ready_first"
	m := fastReady(t, svc, "400ms", "1s")
	var asked atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("/ready", func(http.ResponseWriter, *http.Request) { asked.Add(1) })
	h := m.Instrument(mux, mux)
	start := time.Now()
	get(h, "/nothing")
	time.Sleep(150 * time.Millisecond)
	// Read before the clock, so that a host that stood still proves nothing.
	if n, d := asked.Load(), time.Since(start); n != 0 && d < 400*time.Millisecond {
		t.Fatalf("asked %d times within %s of the first request, interval 400ms", n, d)
	}
	eventually(t, "the first check", func() bool { return asked.Load() >= 1 })
}

// Step 71.3: a /ready that hangs is not ready after the timeout, /metrics
// answers at once all the while, and the hung call is not asked again on
// top of itself. When it comes back the gauge says so.
func TestReady_HangingHandler(t *testing.T) {
	svc := "t_ready_hang"
	m := fastReady(t, svc, "20ms", "100ms")
	release := make(chan struct{})
	var entered atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("/ready", func(http.ResponseWriter, *http.Request) {
		entered.Add(1)
		<-release // deaf to its context, as a read with no deadline is
	})
	h := m.Instrument(mux, mux)
	start := time.Now()
	get(h, "/nothing")

	eventually(t, "ready 0 while /ready hangs", func() bool { return readyValue(t, svc) == "0" })
	if d := time.Since(start); d < 100*time.Millisecond {
		t.Errorf("not ready after %s: before the timeout of 100ms nothing is known", d)
	}
	for range 5 {
		t0 := time.Now()
		out := scrapeService(t, svc)
		if d := time.Since(t0); d > 10*time.Second {
			t.Fatalf("/metrics took %s while /ready hangs", d)
		}
		if !strings.Contains(out, readySeries) {
			t.Fatalf("the gauge went away while /ready hangs:\n%s", out)
		}
		time.Sleep(30 * time.Millisecond)
	}
	if n := entered.Load(); n != 1 {
		t.Errorf("the hung /ready was entered %d times: one call may wait, no more", n)
	}
	if v := readyValue(t, svc); v != "0" {
		t.Errorf("ready = %q while the first call still hangs, want 0", v)
	}

	close(release)
	eventually(t, "ready 1 after the hang ends", func() bool { return readyValue(t, svc) == "1" })
}

// A handler that listens to its context is let go at the timeout.
func TestReady_TimeoutCancelsTheRequest(t *testing.T) {
	svc := "t_ready_cancel"
	m := fastReady(t, svc, "20ms", "50ms")
	var cancelled atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("/ready", func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
		cancelled.Add(1)
	})
	h := m.Instrument(mux, mux)
	get(h, "/nothing")
	eventually(t, "the hung request cancelled twice", func() bool { return cancelled.Load() >= 2 })
	if v := readyValue(t, svc); v != "0" {
		t.Errorf("ready = %q for a /ready that never answers, want 0", v)
	}
}

// A /ready that panics is not ready, and the program lives: net/http would
// have recovered it on a connection.
func TestReady_PanicIsNotReady(t *testing.T) {
	svc := "t_ready_panic"
	m := fastReady(t, svc, "20ms", "1s")
	var asked atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("/ready", func(http.ResponseWriter, *http.Request) {
		asked.Add(1)
		var p *int
		_ = *p
	})
	h := m.Instrument(mux, mux)
	get(h, "/nothing")
	eventually(t, "ready 0 and still checking", func() bool { return readyValue(t, svc) == "0" && asked.Load() >= 3 })
}

// Step 71.4: the check's own request is in no request counter: it would be
// most of a quiet service's traffic.
func TestReady_OwnRequestNotCounted(t *testing.T) {
	svc := "t_ready_uncounted"
	m := fastReady(t, svc, "20ms", "1s")
	var asked atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("/ready", func(http.ResponseWriter, *http.Request) { asked.Add(1) })
	mux.HandleFunc("/health", func(http.ResponseWriter, *http.Request) {})
	h := m.Instrument(mux, mux)
	get(h, "/health")
	eventually(t, "five checks", func() bool { return asked.Load() >= 5 })

	out := scrapeService(t, svc)
	if strings.Contains(out, `path="/ready"`) {
		t.Fatalf("the check counted itself:\n%s", out)
	}
	if !strings.Contains(out, `unheaded_http_requests_total{method="GET",path="/health",service="`+svc+`",status="200"} 1`) {
		t.Fatalf("the one real request is not counted once:\n%s", out)
	}

	get(h, "/ready") // a client's own is counted like any request
	if out := scrapeService(t, svc); !strings.Contains(out, `unheaded_http_requests_total{method="GET",path="/ready",service="`+svc+`",status="200"} 1`) {
		t.Errorf("a client's GET /ready is not counted once:\n%s", out)
	}
}

// Step 71.5: a mux with no /ready of its own exports neither series, and no
// other route is asked in its place: a catch-all would answer 200 for it.
func TestReady_NoReadyPattern(t *testing.T) {
	for name, routes := range map[string][]string{
		"catchall":   {"/", "/health"},
		"postonly":   {"/", "POST /ready"},
		"subtree":    {"/ready/", "/readyz"},
		"wildcard":   {"/{name}"},
		"otherhost":  {"example.org/ready"},
		"headmethod": {"HEAD /ready"},
	} {
		t.Run(name, func(t *testing.T) {
			svc := "t_ready_none_" + name
			m := fastReady(t, svc, "10ms", "1s")
			var others atomic.Int64
			mux := http.NewServeMux()
			for _, p := range routes {
				mux.HandleFunc(p, func(_ http.ResponseWriter, r *http.Request) {
					if strings.HasPrefix(r.URL.Path, "/ready") {
						others.Add(1)
					}
				})
			}
			h := m.Instrument(mux, mux)
			get(h, "/health")
			eventually(t, "five rounds of the ticker", func() bool { return m.ready.rounds.Load() >= 5 })
			if out := scrapeService(t, svc); strings.Contains(out, "unheaded_service_ready") {
				t.Errorf("a service with no /ready says it is ready or not:\n%s", out)
			}
			if n := others.Load(); n != 0 {
				t.Errorf("another route was asked for /ready %d times", n)
			}
		})
	}
}

// A route registered after Instrument is found: the mux is read at each tick.
func TestReady_RouteAddedLater(t *testing.T) {
	svc := "t_ready_later"
	m := fastReady(t, svc, "10ms", "1s")
	mux := http.NewServeMux()
	h := m.Instrument(mux, mux)
	get(h, "/health")
	eventually(t, "three rounds", func() bool { return m.ready.rounds.Load() >= 3 })
	if v := readyValue(t, svc); v != "" {
		t.Fatalf("ready = %q with no /ready route", v)
	}
	mux.HandleFunc("/ready", func(http.ResponseWriter, *http.Request) {})
	eventually(t, "ready 1 once the route exists", func() bool { return readyValue(t, svc) == "1" })
}

// A process that builds its server twice (every test does) is judged by the
// one that serves now.
func TestReady_LatestMuxServes(t *testing.T) {
	svc := "t_ready_latest"
	m := fastReady(t, svc, "20ms", "1s")
	up, down := http.NewServeMux(), http.NewServeMux()
	up.HandleFunc("/ready", func(http.ResponseWriter, *http.Request) {})
	down.HandleFunc("/ready", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) })
	hUp, hDown := m.Instrument(up, up), NewServiceMetrics(svc).Instrument(down, down)

	get(hUp, "/x")
	eventually(t, "ready 1 from the first server", func() bool { return readyValue(t, svc) == "1" })
	get(hDown, "/x")
	eventually(t, "ready 0 from the server that serves now", func() bool { return readyValue(t, svc) == "0" })
}

// Step 71.6: the ticker stops with its context, and what it said goes with
// it: a gauge nobody refreshes is not left standing at 1.
func TestReady_StopsWithContext(t *testing.T) {
	reg := metrics.NewRegistry()
	r, err := newReadiness("t_ready_stop", reg, 10*time.Millisecond, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	var asked atomic.Int64
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		r.Run(ctx, func(context.Context) (bool, bool) { asked.Add(1); return true, true })
		close(done)
	}()
	gather := func() string {
		var b strings.Builder
		if err := reg.Gather(&b); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	eventually(t, "ready 1", func() bool { return strings.Contains(gather(), `unheaded_service_ready{service="t_ready_stop"} 1`) })

	cancel()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("Run did not return when its context ended")
	}
	n := asked.Load()
	time.Sleep(60 * time.Millisecond)
	if asked.Load() != n {
		t.Errorf("the probe was asked after the context ended: %d then %d", n, asked.Load())
	}
	if out := gather(); strings.Contains(out, "unheaded_service_ready") {
		t.Errorf("a stopped check still says ready:\n%s", out)
	}
}

// Run asks at once: a program that starts it has said it can be asked.
func TestReady_RunAsksAtOnce(t *testing.T) {
	r, err := newReadiness("t_ready_at_once", metrics.NewRegistry(), time.Hour, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var asked atomic.Int64
	go r.Run(ctx, func(context.Context) (bool, bool) { asked.Add(1); return false, true })
	eventually(t, "the first check without waiting an hour", func() bool { return asked.Load() == 1 })
	eventually(t, "the verdict", func() bool { v, ok := r.value(); return ok && v == 0 })
}

// A verdict nobody has renewed for two rounds is not repeated: if the
// ticker is ever stuck, the series goes absent and the rule's absent twin
// speaks, instead of a 1 that is hours old.
func TestReady_OldVerdictIsNotRepeated(t *testing.T) {
	r, err := newReadiness("t_ready_old", metrics.NewRegistry(), 15*time.Second, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0)
	r.now = func() time.Time { return now }
	r.set(true, true, "test")
	if v, ok := r.value(); !ok || v != 1 {
		t.Fatalf("a fresh verdict: %v %v", v, ok)
	}
	if at, ok := r.checkedAt(); !ok || at != 1_800_000_000 {
		t.Fatalf("checked-at: %v %v", at, ok)
	}
	now = now.Add(40 * time.Second) // two rounds of 15s + 5s
	if _, ok := r.value(); !ok {
		t.Error("a verdict 40s old is dropped; two rounds of interval and timeout are 40s")
	}
	// The time is when the verdict was made, not when it is read: read 40s
	// later it must say so, or nothing outside the process can see it age.
	if at, ok := r.checkedAt(); !ok || at != 1_800_000_000 {
		t.Errorf("checked-at read 40s later: %v %v, want the time of the verdict, 1800000000", at, ok)
	}
	now = now.Add(time.Second)
	if v, ok := r.value(); ok {
		t.Errorf("a verdict 41s old is still given as %v", v)
	}
	if _, ok := r.checkedAt(); ok {
		t.Error("checked-at stays when the verdict is gone")
	}
	r.set(false, false, "test") // the probe has nothing to say
	if _, ok := r.value(); ok {
		t.Error("unknown is exported as a value")
	}
}

// WatchReady is the same check for a program outside the middleware, on a
// registry of its own.
func TestWatchReady(t *testing.T) {
	t.Setenv(EnvReadyCheckInterval, "1s")
	t.Setenv(EnvReadyCheckTimeout, "1s")
	reg := metrics.NewRegistry()
	mux := http.NewServeMux()
	var ok atomic.Bool
	mux.HandleFunc("GET /ready", func(w http.ResponseWriter, _ *http.Request) {
		if !ok.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := WatchReady(ctx, "t_watch", reg, MuxReady(mux)); err != nil {
		t.Fatal(err)
	}
	gather := func() string {
		var b strings.Builder
		_ = reg.Gather(&b)
		return b.String()
	}
	eventually(t, "ready 0", func() bool { return strings.Contains(gather(), `unheaded_service_ready{service="t_watch"} 0`) })
	ok.Store(true)
	eventually(t, "ready 1", func() bool { return strings.Contains(gather(), `unheaded_service_ready{service="t_watch"} 1`) })

	t.Setenv(EnvReadyCheckInterval, "-1s")
	if err := WatchReady(ctx, "t_watch_bad", reg, MuxReady(mux)); err == nil {
		t.Error("WatchReady took a negative interval")
	}
	t.Setenv(EnvReadyCheckInterval, "1s")
	if err := WatchReady(ctx, "", reg, MuxReady(mux)); err == nil {
		t.Error("WatchReady took a service with no name")
	}
	if err := WatchReady(ctx, "t_watch_none", reg, nil); err == nil {
		t.Error("WatchReady took no probe")
	}
}

// A service that stays ready keeps its two series: every round renews the
// verdict, changed or not. (If only a change renewed it, a healthy service
// would vanish after two rounds and come back when it broke.)
func TestReady_SteadyVerdictIsRenewed(t *testing.T) {
	r, err := newReadiness("t_ready_steady", metrics.NewRegistry(), 10*time.Millisecond, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	// A clock of the test's own: how long the host takes for a round is not
	// what is asked here.
	var clock atomic.Int64
	r.now = func() time.Time { return time.Unix(0, clock.Load()) }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go r.Run(ctx, func(context.Context) (bool, bool) { return true, true })
	for range 10 { // ten minutes: a verdict stands for two
		clock.Add(int64(time.Minute))
		done := r.rounds.Load()
		eventually(t, "two more rounds", func() bool { return r.rounds.Load() >= done+2 })
		if v, ok := r.value(); !ok || v != 1 {
			t.Fatalf("ready = %v, known %v, for a service that answers 200 all along", v, ok)
		}
	}
}

// serve puts h on a real server on loopback and returns it with its URL.
func serve(t *testing.T, h http.Handler) (*http.Server, string) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: time.Second}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })
	return srv, "http://" + l.Addr().String()
}

func fetch(t *testing.T, url string) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
}

// Step 71.6 on the Instrument path: the check ends when the server that
// served it is shut down. Its goroutine returns, what it said goes with it,
// and /ready is not asked against dependencies that are being closed.
func TestReady_StopsWhenTheServerShutsDown(t *testing.T) {
	svc := "t_ready_shutdown"
	m := fastReady(t, svc, "10ms", "1s")
	var asked atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("/ready", func(http.ResponseWriter, *http.Request) { asked.Add(1) })
	mux.HandleFunc("/x", func(http.ResponseWriter, *http.Request) {})
	srv, url := serve(t, m.Instrument(mux, mux))
	fetch(t, url+"/x")
	eventually(t, "ready 1", func() bool { return readyValue(t, svc) == "1" })
	ended := m.ready.ended()
	if ended == nil {
		t.Fatal("no check is running though the gauge is there")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ended:
	case <-time.After(2 * time.Second):
		t.Fatal("the check's goroutine is still there 2s after Shutdown")
	}
	if v := readyValue(t, svc); v != "" {
		t.Errorf("ready = %q after Shutdown, want no series", v)
	}
	n := asked.Load()
	time.Sleep(60 * time.Millisecond)
	if asked.Load() != n {
		t.Errorf("/ready was asked after Shutdown: %d then %d", n, asked.Load())
	}
	if m.ready.ended() != nil {
		t.Error("a check is running again though nothing was served since Shutdown")
	}
}

// One server of two shut down: the check ends with it, and the next request
// the other one answers starts it again. A request that still reaches the
// handler in the name of the server that is down starts nothing.
func TestReady_AnotherServerStartsItAgain(t *testing.T) {
	svc := "t_ready_two_servers"
	m := fastReady(t, svc, "10ms", "1s")
	mux := http.NewServeMux()
	mux.HandleFunc("/ready", func(http.ResponseWriter, *http.Request) {})
	mux.HandleFunc("/x", func(http.ResponseWriter, *http.Request) {})
	h := m.Instrument(mux, mux)
	a, urlA := serve(t, h)
	_, urlB := serve(t, h)
	fetch(t, urlA+"/x")
	eventually(t, "ready 1 through the first server", func() bool { return readyValue(t, svc) == "1" })
	first := m.ready.ended()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := a.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-first:
	case <-time.After(2 * time.Second):
		t.Fatal("the check did not end when its server shut down")
	}
	late := httptest.NewRequest(http.MethodGet, "/x", nil)
	late = late.WithContext(context.WithValue(late.Context(), http.ServerContextKey, a))
	h.ServeHTTP(httptest.NewRecorder(), late)
	time.Sleep(30 * time.Millisecond)
	if m.ready.ended() != nil {
		t.Fatal("a request on the server that is shut down started the check again")
	}

	fetch(t, urlB+"/x")
	eventually(t, "ready 1 again through the server that still serves", func() bool { return readyValue(t, svc) == "1" })
}
