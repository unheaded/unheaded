// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package httputil

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"unheaded/pkg/logger"
)

// syncBuffer is a buffer a server's goroutines may write while a test reads.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) lines(t *testing.T) []map[string]any {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []map[string]any
	for l := range strings.Lines(s.b.String()) {
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("not JSON: %q", l)
		}
		out = append(out, m)
	}
	return out
}

// waitLines waits for n lines: the end of a hijacked connection is written by
// whoever closes it.
func (s *syncBuffer) waitLines(t *testing.T, n int) []map[string]any {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if got := s.lines(t); len(got) >= n || time.Now().After(deadline) {
			if len(got) != n {
				t.Fatalf("%d lines, want %d: %v", len(got), n, got)
			}
			return got
		}
	}
}

func accessLogged(t *testing.T, target string, status int, cfg AccessConfig, mod ...func(*http.Request)) map[string]any {
	t.Helper()
	var buf syncBuffer
	h := AccessLog(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
	}), zerolog.New(&buf).Level(zerolog.DebugLevel), cfg)
	r := httptest.NewRequest(http.MethodGet, target, nil)
	for _, m := range mod {
		m(r)
	}
	h.ServeHTTP(httptest.NewRecorder(), r)
	return buf.waitLines(t, 1)[0]
}

// The rule of S-POSTERN-GATE Q9, one row a line. Probes were most of west's
// log lines (ADR-147, Developer D15: 247 lines a minute).
func TestAccessLog_Level(t *testing.T) {
	cfg := AccessConfig{Quiet: []string{"/js/", "/styles.css"}}
	for _, tc := range []struct {
		path   string
		status int
		want   string
	}{
		{"/health", 200, "debug"}, {"/ready", 200, "debug"}, {"/live", 200, "debug"}, {"/metrics", 200, "debug"},
		{"/js/board.js", 200, "debug"}, {"/js/board.js", 304, "debug"}, {"/styles.css", 200, "debug"},
		{"/auth/auth.js", 200, "debug"}, {"/auth/nav.js", 200, "debug"}, {"/favicon.ico", 200, "debug"},
		{"/", 200, "info"}, {"/api/v1/tasks", 200, "info"}, {"/api/v1/tasks", 303, "info"},
		{"/js", 200, "info"}, {"/styles.css/x", 200, "info"}, {"/auth/me", 200, "info"},
		{"/api/v1/tasks", 401, "warn"}, {"/api/v1/tasks", 429, "warn"}, {"/js/none.js", 404, "warn"}, {"/metrics", 403, "warn"},
		{"/api/v1/tasks", 500, "error"}, {"/health", 503, "error"}, {"/js/board.js", 502, "error"},
	} {
		if got := accessLogged(t, tc.path, tc.status, cfg)["level"]; got != tc.want {
			t.Errorf("%s %d logged at %v, want %s", tc.path, tc.status, got, tc.want)
		}
	}
}

// Whatever the answer, the class is the code's and the level is the class's.
func TestAccessLog_LevelClassAndCodeAgree(t *testing.T) {
	level := map[string]string{"2xx": "info", "3xx": "info", "4xx": "warn", "5xx": "error"}
	for status := 200; status < 600; status++ {
		line := accessLogged(t, "/x", status, AccessConfig{})
		class := string("012345"[status/100]) + "xx"
		if line["status"] != float64(status) || line["status_class"] != class || line["level"] != level[class] {
			t.Errorf("%d: status %v, class %v, level %v", status, line["status"], line["status_class"], line["level"])
		}
	}
}

func TestAccessLog_Fields(t *testing.T) {
	proxies, err := ParseTrustedProxies("172.28.1.200")
	if err != nil {
		t.Fatal(err)
	}
	line := accessLogged(t, "/api/v1/tasks?token=hunter2", http.StatusCreated,
		AccessConfig{Proxies: proxies, RequestID: func(context.Context) string { return "req-1" }},
		func(r *http.Request) {
			r.RemoteAddr = "172.28.1.200:4000"
			r.Header.Set("X-Forwarded-For", "203.0.113.9")
		})
	for k, want := range map[string]any{
		"method": "GET", "path": "/api/v1/tasks", "status": 201.0, "status_class": "2xx",
		"remote_addr": "172.28.1.200:4000", "client": "203.0.113.9", "via": "trusted",
		"request_id": "req-1", "message": "request",
	} {
		if line[k] != want {
			t.Errorf("%s = %v, want %v", k, line[k], want)
		}
	}
	if _, ok := line["duration"].(float64); !ok {
		t.Errorf("no duration in %v", line)
	}
	if _, ok := line["event"]; ok {
		t.Errorf("a plain request has an event: %v", line)
	}
	if raw, _ := json.Marshal(line); bytes.Contains(raw, []byte("hunter2")) || bytes.Contains(raw, []byte("token")) {
		t.Errorf("the query is in the line: %s", raw)
	}
	line = accessLogged(t, "/x", 200, AccessConfig{}, func(r *http.Request) {
		r.RemoteAddr = "192.0.2.1:9"
		r.Header.Set("X-Forwarded-For", "203.0.113.9")
	})
	if line["client"] != "192.0.2.1" || line["via"] != "unknown" {
		t.Errorf("undeclared proxy: client %v via %v", line["client"], line["via"])
	}
}

// pkg/logger writes the same fields: there is one function for both.
func TestLogAccess_LevelsThroughPkgLogger(t *testing.T) {
	for status, want := range map[int]string{200: "info", 404: "warn", 500: "error"} {
		var buf bytes.Buffer
		LogAccess(logger.New(&buf))(AccessRecord{Path: "/x", Status: status})
		if !strings.Contains(buf.String(), `"level":"`+want+`"`) {
			t.Errorf("%d: %s, want level %s", status, buf.String(), want)
		}
	}
	var buf bytes.Buffer
	LogAccess(logger.New(&buf).SetLevel(logger.InfoLevel))(AccessRecord{Path: "/health", Status: 200, Quiet: true})
	if buf.Len() != 0 {
		t.Errorf("a probe answered 200 at info: %s", buf.String())
	}
}

func TestAccessFields_SameThroughEitherLogger(t *testing.T) {
	a := AccessRecord{Event: EventEnd, Method: "GET", Path: "/ws", Status: 101, Duration: 1500 * time.Microsecond,
		RemoteAddr: "192.0.2.1:9", Client: "192.0.2.1", Via: ViaDirect, RequestID: "r"}
	var z, l bytes.Buffer
	zl := zerolog.New(&z)
	AccessFields(zl.Info(), a).Msg("request")
	AccessFields(logger.New(&l).Info(), a).Msg("request")
	var fromZ, fromL map[string]any
	if err := json.Unmarshal(z.Bytes(), &fromZ); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(l.Bytes(), &fromL); err != nil {
		t.Fatal(err)
	}
	for k, v := range fromZ {
		if fromL[k] != v {
			t.Errorf("%s: %v through pkg/logger, %v through zerolog", k, fromL[k], v)
		}
	}
	if fromZ["status_class"] != "1xx" || fromZ["duration"] != 1.5 {
		t.Errorf("line: %v", fromZ)
	}
}

// The request line is the caller's, and up to a megabyte long.
func TestAccessLog_BoundsWhatTheCallerWrites(t *testing.T) {
	line := accessLogged(t, "/"+strings.Repeat("a", 100_000), 404, AccessConfig{}, func(r *http.Request) {
		r.Method = strings.Repeat("M", 1000)
	})
	if p, _ := line["path"].(string); len(p) > maxLogPath+3 || !strings.HasPrefix(p, "/aaa") {
		t.Errorf("path of %d bytes", len(p))
	}
	if m, _ := line["method"].(string); len(m) > maxLogMethod+3 {
		t.Errorf("method of %d bytes", len(m))
	}
}

func TestAccessLog_AStreamHasALineAtEachEnd(t *testing.T) {
	var buf syncBuffer
	release := make(chan struct{})
	h := AccessLog(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(": hello\n\n"))
		w.(http.Flusher).Flush()
		<-release
	}), zerolog.New(&buf), AccessConfig{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v1/stream", nil))
	}()
	open := buf.waitLines(t, 1)[0]
	if open["event"] != EventOpen || open["status"] != 200.0 || open["level"] != "info" {
		t.Errorf("at the open: %v", open)
	}
	close(release)
	<-done
	if end := buf.waitLines(t, 2)[1]; end["event"] != EventEnd || end["status"] != 200.0 {
		t.Errorf("at the end: %v", end)
	}
}

// A refused stream is a refusal, with one line.
func TestAccessLog_ARefusedStreamHasOneLine(t *testing.T) {
	var buf syncBuffer
	h := AccessLog(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusServiceUnavailable)
	}), zerolog.New(&buf), AccessConfig{})
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v1/stream", nil))
	if got := buf.waitLines(t, 1)[0]; got["event"] != nil || got["level"] != "error" {
		t.Errorf("line: %v", got)
	}
}

// A WebSocket handler hijacks, starts its pumps and returns: the end is when
// the connection closes, once however often it is closed.
func TestAccessLog_AHijackedConnectionEndsWhenItCloses(t *testing.T) {
	var buf syncBuffer
	conns := make(chan net.Conn, 1)
	srv := httptest.NewServer(AccessLog(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		c, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
		_ = rw.Flush()
		conns <- c
	}), zerolog.New(&buf), AccessConfig{}))
	defer srv.Close()
	client, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	_, _ = client.Write([]byte("GET /ws HTTP/1.1\r\nHost: x\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n"))
	if l, err := bufio.NewReader(client).ReadString('\n'); err != nil || !strings.Contains(l, "101") {
		t.Fatalf("%q %v", l, err)
	}
	conn := <-conns
	if open := buf.waitLines(t, 1)[0]; open["event"] != EventOpen || open["status"] != 101.0 || open["status_class"] != "1xx" {
		t.Errorf("at the open: %v", open)
	}
	_ = conn.Close()
	_ = conn.Close()
	if end := buf.waitLines(t, 2)[1]; end["event"] != EventEnd || end["status"] != 101.0 {
		t.Errorf("at the end: %v", end)
	}
}

func TestAccessLog_APanicIsA500(t *testing.T) {
	var buf syncBuffer
	h := AccessLog(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("x") }), zerolog.New(&buf), AccessConfig{})
	func() {
		defer func() { _ = recover() }()
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/x", nil))
	}()
	if got := buf.waitLines(t, 1)[0]; got["status"] != 500.0 || got["level"] != "error" {
		t.Errorf("line: %v", got)
	}
}
