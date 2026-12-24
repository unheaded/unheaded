// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"unheaded/cmd/dashboard-backend/internal/events"
	"unheaded/pkg/logger"
	wotanClient "unheaded/pkg/wotan-client"
)

// syncBuf is a log sink a test reads while goroutines still write.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

// lines are the log's JSON lines so far.
func (s *syncBuf) lines(t *testing.T) []map[string]any {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []map[string]any
	sc := bufio.NewScanner(bytes.NewReader(s.b.Bytes()))
	for sc.Scan() {
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("log line %q: %v", sc.Text(), err)
		}
		out = append(out, m)
	}
	return out
}

// absentConfig is the configuration of a host that says it has no bus.
func absentConfig() *Config {
	cfg := DefaultConfig()
	cfg.ListenAddr = "127.0.0.1:0"
	cfg.WotanAddr = ""
	cfg.WotanAbsent = true
	cfg.EventsConfig = &events.Config{
		Absent:            true,
		ServiceName:       "dashboard-backend",
		Topics:            []string{"timeline.*", "tasks.*", "system.health.consensus", "traces.correlated"},
		ReconnectInterval: 2 * time.Millisecond, // a retry loop would show at once
	}
	return cfg
}

func newAbsentServer(t *testing.T, out *syncBuf) *Server {
	t.Helper()
	log := testLogger()
	if out != nil {
		log = logger.New(out)
	}
	srv, err := NewServer(absentConfig(), log)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	return srv
}

func startServer(t *testing.T, srv *Server) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		shut, done := context.WithTimeout(context.Background(), 5*time.Second)
		defer done()
		_ = srv.Shutdown(shut)
	})
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
}

func TestWotanAbsentFromEnv(t *testing.T) {
	for _, c := range []struct {
		value   string
		absent  bool
		refused bool
	}{
		{"", false, false},
		{"absent", true, false},
		{"Absent", false, true},
		{"off", false, true},
		{"false", false, true},
		{"none", false, true},
		{"present", false, true},
		{" absent", false, true},
	} {
		t.Setenv(EnvWotan, c.value)
		got, err := WotanAbsentFromEnv()
		if (err != nil) != c.refused || got != c.absent {
			t.Errorf("%s=%q: absent %v, err %v; want absent %v, refused %v", EnvWotan, c.value, got, err, c.absent, c.refused)
		}
		if err != nil && !strings.Contains(err.Error(), EnvWotan) {
			t.Errorf("the refusal of %q does not name the key: %v", c.value, err)
		}
	}
}

// An empty address never means "no bus": that takes the setting. And the
// setting beside an address or a client is a contradiction, not a choice.
func TestOnlyTheSettingMakesTheBusAbsent(t *testing.T) {
	empty := DefaultConfig()
	empty.WotanAddr = ""
	if err := empty.Validate(); err == nil {
		t.Fatal("an empty Wotan address was accepted without the setting")
	}
	if _, err := NewServer(empty, testLogger()); err == nil {
		t.Fatal("a server was built on an empty Wotan address without the setting")
	}
	if err := absentConfig().Validate(); err != nil {
		t.Fatalf("the setting alone was refused: %v", err)
	}
	both := absentConfig()
	both.WotanAddr = "localhost:18000"
	if err := both.Validate(); err == nil {
		t.Fatal("absent with an address was accepted")
	}
	held := absentConfig()
	held.WotanClient = &wotanClient.Client{}
	if err := held.Validate(); err == nil {
		t.Fatal("absent with a client was accepted")
	}
	// The events part follows the server's when it is left out.
	bare := DefaultConfig()
	bare.WotanAddr, bare.WotanAbsent = "", true
	if err := bare.Validate(); err != nil || !bare.EventsConfig.Absent {
		t.Fatalf("defaults under the setting: err %v, events absent %v", err, bare.EventsConfig != nil && bare.EventsConfig.Absent)
	}
	// And one that disagrees is refused.
	split := absentConfig()
	split.EventsConfig.Absent, split.EventsConfig.WotanAddr = false, "localhost:18000"
	if err := split.Validate(); err == nil {
		t.Fatal("a server without a bus took an event streamer with one")
	}
}

// With the setting the server says so once, at info level, and then nothing
// subscribes, retries or complains.
func TestAnAbsentBusIsSaidOnceAndNothingRetries(t *testing.T) {
	var out syncBuf
	srv := newAbsentServer(t, &out)
	startServer(t, srv)
	time.Sleep(150 * time.Millisecond) // 75 reconnect intervals

	if srv.eventStreamer.IsRunning() {
		t.Error("the event streamer runs without a bus")
	}
	if srv.ebpfIngestor != nil || srv.persistsHealth() {
		t.Errorf("ingestor %v, persists health %v; want neither", srv.ebpfIngestor, srv.persistsHealth())
	}
	said := 0
	for _, l := range out.lines(t) {
		msg, _ := l["message"].(string)
		level, _ := l["level"].(string)
		low := strings.ToLower(msg)
		if strings.Contains(low, "wotan absent") {
			said++
			if level != "info" {
				t.Errorf("said at level %q, want info: %v", level, l)
			}
			if l["setting"] != EnvWotan+"=absent" {
				t.Errorf("the line does not name the setting: %v", l)
			}
			continue
		}
		for _, word := range []string{"wotan", "subscrib", "event streamer", "ebpf ingestor", "health persistence: "} {
			if strings.Contains(low, word) && !strings.Contains(low, "starting dashboard backend") {
				t.Errorf("a bus line (%s) on a host with no bus: %v", level, l)
			}
		}
	}
	if said != 1 {
		t.Fatalf("the absence was said %d times, want once", said)
	}
}

// Without the setting the start says nothing about absence.
func TestAPresentBusIsNotCalledAbsent(t *testing.T) {
	var out syncBuf
	cfg := DefaultConfig()
	cfg.ListenAddr, cfg.WotanAddr = "127.0.0.1:0", "localhost:19999"
	srv, err := NewServer(cfg, logger.New(&out))
	if err != nil {
		t.Fatal(err)
	}
	startServer(t, srv)
	if !srv.eventStreamer.IsRunning() {
		t.Error("the event streamer does not run on a host with a bus")
	}
	for _, l := range out.lines(t) {
		if msg, _ := l["message"].(string); strings.Contains(strings.ToLower(msg), "absent") {
			t.Errorf("absence said without the setting: %v", l)
		}
	}
}

func TestReadyReportsAnAbsentBusAndDoesNotFailForIt(t *testing.T) {
	t.Setenv("WELL_PASSWORD", "")
	srv := newAbsentServer(t, nil)
	srv.started = true
	code, body, _ := getReady(t, srv)
	checks, _ := body["checks"].(map[string]any)
	if code != http.StatusOK || body["status"] != "ready" || checks["wotan"] != "absent" {
		t.Fatalf("%d %v", code, body)
	}
	// Another dependency still fails it, and the bus is still named absent.
	srv.readyState = readiness{}
	t.Setenv("WELL_PASSWORD", "x")
	code, body, _ = getReady(t, srv)
	checks, _ = body["checks"].(map[string]any)
	if f, _ := body["failed"].([]any); code != http.StatusServiceUnavailable || len(f) != 1 || f[0] != "well" || checks["wotan"] != "absent" {
		t.Fatalf("%d %v", code, body)
	}
}

// A bus that is configured and does not answer still fails /ready.
func TestReadyFailsForABusThatIsConfiguredAndDown(t *testing.T) {
	t.Setenv("WELL_PASSWORD", "")
	wc, err := wotanClient.NewClientWithGRPC("http://127.0.0.1:1", "127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = wc.Close() })
	cfg := DefaultConfig()
	cfg.WotanAddr, cfg.WotanClient = "http://127.0.0.1:1", wc
	srv, err := NewServer(cfg, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	srv.started = true
	code, body, _ := getReady(t, srv)
	checks, _ := body["checks"].(map[string]any)
	if f, _ := body["failed"].([]any); code != http.StatusServiceUnavailable || len(f) != 1 || f[0] != "wotan" || checks["wotan"] != "down" {
		t.Fatalf("%d %v", code, body)
	}
}

// Nor does a client that could not be built pass for "no bus".
func TestReadyFailsWhenTheBusIsConfiguredAndHasNoClient(t *testing.T) {
	t.Setenv("WELL_PASSWORD", "")
	srv := newTestServer(t) // an address, no client, no setting
	srv.started = true
	code, body, _ := getReady(t, srv)
	checks, _ := body["checks"].(map[string]any)
	if f, _ := body["failed"].([]any); code != http.StatusServiceUnavailable || len(f) != 1 || f[0] != "wotan" || checks["wotan"] != "down" {
		t.Fatalf("%d %v", code, body)
	}
}

// What only the bus feeds says that it is off here: no empty list that reads
// as "nothing happened".
func TestBusFedRoutesSayTheBusIsAbsent(t *testing.T) {
	srv := newAbsentServer(t, nil)
	for _, path := range []string{
		"/api/v1/events", "/api/v1/events?limit=5", "/api/v1/events/summary",
		"/api/v1/flows", "/api/v1/ebpf/events", "/api/v1/traces",
	} {
		w := httptest.NewRecorder()
		srv.mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		var body map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		if w.Code != http.StatusServiceUnavailable || body["error"] != "wotan absent" || body["wotan"] != "absent" {
			t.Errorf("GET %s = %d %s", path, w.Code, w.Body.String())
		}
		if d, _ := body["detail"].(string); !strings.Contains(d, EnvWotan) {
			t.Errorf("GET %s: the detail does not name the setting: %q", path, d)
		}
		for _, k := range []string{"events", "active_flows", "traces", "count", "total"} {
			if _, ok := body[k]; ok {
				t.Errorf("GET %s carries %q beside the refusal", path, k)
			}
		}
		// Reads only: a write is refused as before.
		w = httptest.NewRecorder()
		srv.mux.ServeHTTP(w, httptest.NewRequest(http.MethodPost, strings.SplitN(path, "?", 2)[0], nil))
		if w.Code != http.StatusMethodNotAllowed {
			t.Errorf("POST %s = %d, want 405", path, w.Code)
		}
	}

	// The eBPF counters keep their "inactive" shape (the page reads it) and
	// give the reason.
	code, body := getJSON(t, srv.handleEBPFStats, "/api/v1/ebpf/stats")
	if msg, _ := body["message"].(string); code != http.StatusOK || body["active"] != false || body["wotan"] != "absent" || !strings.Contains(msg, EnvWotan) {
		t.Errorf("ebpf/stats = %d %v", code, body)
	}
	// Answers made of several sources name the missing one.
	code, body = getJSON(t, srv.handleStats, "/api/v1/stats")
	if ev, _ := body["events"].(map[string]any); code != http.StatusOK || ev["wotan"] != "absent" || len(ev) != 1 {
		t.Errorf("stats = %d events %v", code, body["events"])
	}
	vm := newVMServer(t, fullVM())
	vm.config.WotanAbsent = true
	code, body = getJSON(t, vm.handleAggregated, "/api/v1/aggregated")
	if ev, _ := body["events"].(map[string]any); code != http.StatusOK || ev["wotan"] != "absent" || len(ev) != 1 {
		t.Errorf("aggregated = %d events %v", code, body["events"])
	}
}

// Without the setting these routes answer as they did.
func TestBusFedRoutesAreUnchangedWithoutTheSetting(t *testing.T) {
	srv := newTestServer(t)
	for path, want := range map[string]int{
		"/api/v1/events":         http.StatusOK,
		"/api/v1/events/summary": http.StatusOK,
		"/api/v1/flows":          http.StatusServiceUnavailable, // no ingestor in a test
		"/api/v1/ebpf/events":    http.StatusOK,
		"/api/v1/ebpf/stats":     http.StatusOK,
		"/api/v1/traces":         http.StatusOK,
		"/api/v1/stats":          http.StatusOK,
	} {
		w := httptest.NewRecorder()
		srv.mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != want || strings.Contains(w.Body.String(), "absent") {
			t.Errorf("GET %s = %d %s, want %d and no word of absence", path, w.Code, w.Body.String(), want)
		}
	}
}

func hasTarget(s *Server, name string) bool {
	for _, tg := range s.healthMonitor.GetTargets() {
		if tg.Name == name {
			return true
		}
	}
	return false
}

// The default "wotan" health target would be unhealthy for ever on a host
// without one and hold its dashboard at "unhealthy"; a services file that
// names a Wotan (another host's) is still followed.
func TestAnAbsentBusIsNoHealthTarget(t *testing.T) {
	srv := newAbsentServer(t, nil)
	startServer(t, srv)
	if hasTarget(srv, "wotan") || !hasTarget(srv, "timeguru") {
		t.Errorf("absent: wotan target %v, timeguru target %v; want only timeguru", hasTarget(srv, "wotan"), hasTarget(srv, "timeguru"))
	}

	cfg := absentConfig()
	cfg.ServiceEndpoints = map[string]string{"wotan": "192.0.2.1:18000"}
	named, err := NewServer(cfg, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	startServer(t, named)
	if !hasTarget(named, "wotan") {
		t.Error("a Wotan named in the services file is not watched")
	}

	if present := newStartedTestServer(t); !hasTarget(present, "wotan") {
		t.Error("a host with a bus lost its wotan health target")
	}
}
