// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package logs

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"unheaded/cmd/dashboard-backend/internal/logsource"
)

// store is a log store whose lines become readable when add is called.
type store struct {
	mu    sync.Mutex
	lines []logsource.Entry
	err   error
	last  logsource.Filter
	hold  chan struct{} // while not nil, a Query waits for it or its caller
	reads int
}

func (s *store) add(es ...logsource.Entry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lines = append(s.lines, es...)
}

func (s *store) fail(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.err = err
}

func (s *store) Query(ctx context.Context, f logsource.Filter) ([]logsource.Entry, error) {
	s.mu.Lock()
	hold := s.hold
	s.last = f
	s.reads++
	s.mu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return nil, s.err
	}
	out := []logsource.Entry{}
	for _, e := range s.lines {
		if !e.Timestamp.Before(f.From) && e.Timestamp.Before(f.To) {
			out = append(out, e)
		}
	}
	if len(out) > f.Limit {
		out = out[len(out)-f.Limit:]
	}
	return out, nil
}

func (s *store) Services(context.Context, time.Time) ([]string, error) {
	return []string{"unheaded-wotan"}, s.err
}

func line(id string, ago time.Duration) logsource.Entry {
	return logsource.Entry{ID: id, Timestamp: time.Now().Add(-ago).UTC(), Host: "west", Service: "unheaded-wotan", Level: "info", Message: "line " + id}
}

func quick() Settings {
	return Settings{TailInterval: 20 * time.Millisecond, TailOverlap: time.Minute, Keepalive: 200 * time.Millisecond, StreamLife: time.Minute, MaxStreams: 4}
}

// serve runs v behind a server whose WriteTimeout is 1 s, as the dashboard's
// is 30 s.
func serve(t *testing.T, v *Viewer, h2 bool) (*http.Client, string) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/ws/logs", v.Stream)
	mux.HandleFunc("/slow", func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(1500 * time.Millisecond)
		_, _ = io.WriteString(w, "too late")
	})
	srv := httptest.NewUnstartedServer(mux)
	srv.Config.WriteTimeout = time.Second
	if h2 {
		srv.EnableHTTP2 = true
		srv.StartTLS()
	} else {
		srv.Start()
	}
	t.Cleanup(func() { v.Close(); srv.Close() })
	return srv.Client(), srv.URL
}

// events reads a stream's blocks into a channel until it ends.
func events(t *testing.T, c *http.Client, url string) (<-chan string, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" || resp.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("%d %v", resp.StatusCode, resp.Header)
	}
	ch := make(chan string, 4096)
	go func() {
		defer close(ch)
		defer func() { _ = resp.Body.Close() }()
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(nil, 1<<20)
		var block []string
		for sc.Scan() {
			if sc.Text() == "" {
				ch <- strings.Join(block, "\n")
				block = nil
				continue
			}
			block = append(block, sc.Text())
		}
	}()
	t.Cleanup(cancel)
	return ch, cancel
}

// until returns the first block that holds want, and those before it.
func until(t *testing.T, ch <-chan string, want string, within time.Duration) (before []string, got string) {
	t.Helper()
	end := time.After(within)
	for {
		select {
		case b, ok := <-ch:
			if !ok {
				t.Fatalf("the stream ended before %q; had %q", want, before)
			}
			if strings.Contains(b, want) {
				return before, b
			}
			before = append(before, b)
		case <-end:
			t.Fatalf("no %q in %s; had %q", want, within, before)
		}
	}
}

func TestTheStreamOutlivesTheServersWriteTimeout(t *testing.T) {
	for _, h2 := range []bool{false, true} {
		t.Run(fmt.Sprintf("HTTP/2 %v", h2), func(t *testing.T) {
			s := &store{}
			c, url := serve(t, New(s, quick()), h2)
			ch, _ := events(t, c, url+"/ws/logs")
			if _, got := until(t, ch, ": open", 2*time.Second); !strings.Contains(got, "retry: 5000") {
				t.Errorf("first block %q", got)
			}
			start, kept := time.Now(), 0
			for time.Since(start) < 2500*time.Millisecond {
				until(t, ch, ": keepalive", time.Second)
				kept++
			}
			if kept < 5 {
				t.Errorf("%d keepalives in 2.5 s", kept)
			}
			s.add(line("late", 0))
			until(t, ch, `"id":"late"`, time.Second)
			// Every other route keeps the limit.
			if resp, err := c.Get(url + "/slow"); err == nil {
				b, rerr := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				if rerr == nil && len(b) > 0 {
					t.Errorf("a slow answer got through: %q", b)
				}
			}
		})
	}
}

func TestEachLineOnceAlsoWhenItComesLate(t *testing.T) {
	s := &store{}
	s.add(line("old", 2*time.Minute), line("a", 40*time.Second))
	c, url := serve(t, New(s, quick()), false)
	ch, _ := events(t, c, url+"/ws/logs?service=wotan&level=info&search=line&from=2001-01-01T00:00:00Z")
	if before, _ := until(t, ch, `"id":"a"`, 2*time.Second); strings.Contains(strings.Join(before, ""), "old") {
		t.Error("a line older than the overlap")
	}
	s.add(line("b", 0))
	until(t, ch, `"id":"b"`, time.Second)
	// Older than what was sent already, readable only now: another host's batch.
	s.add(line("from-east", 30*time.Second))
	_, got := until(t, ch, `"id":"from-east"`, time.Second)
	var e logsource.Entry
	if err := json.Unmarshal([]byte(strings.TrimPrefix(got, "data: ")), &e); err != nil || e.Message != "line from-east" || e.Host != "west" {
		t.Errorf("%q: %+v %v", got, e, err)
	}
	time.Sleep(200 * time.Millisecond)
	s.add(line("z", 0))
	if before, _ := until(t, ch, `"id":"z"`, time.Second); strings.Contains(strings.Join(before, ""), "data:") {
		t.Errorf("a line twice: %q", before)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.last.Service != "wotan" || s.last.Level != "info" || s.last.Search != "line" || s.last.Limit != logsource.MaxLimit || time.Since(s.last.From) > 2*time.Minute {
		t.Errorf("asked for %+v", s.last)
	}
}

func TestATroubledStoreIsSaidAndTheStreamGoesOn(t *testing.T) {
	s := &store{}
	s.fail(fmt.Errorf("%w: status 500, code 241", logsource.ErrUnavailable))
	c, url := serve(t, New(s, quick()), false)
	ch, _ := events(t, c, url+"/ws/logs")
	if _, got := until(t, ch, "event: trouble", time.Second); !strings.Contains(got, "does not answer") || strings.Contains(got, "241") {
		t.Errorf("%q", got)
	}
	s.add(line("after", 0))
	s.fail(nil)
	until(t, ch, "data: {}", time.Second)
	until(t, ch, `"id":"after"`, time.Second)
}

func TestMoreThanOneLookReadsIsSaid(t *testing.T) {
	s := &store{}
	c, url := serve(t, New(s, quick()), false)
	ch, _ := events(t, c, url+"/ws/logs")
	s.add(line("first", 0))
	until(t, ch, `"id":"first"`, time.Second)
	flood := make([]logsource.Entry, logsource.MaxLimit+50)
	for i := range flood {
		flood[i] = line(fmt.Sprintf("f%04d", i), 0)
	}
	s.add(flood...)
	until(t, ch, "event: skipped", 2*time.Second)
	until(t, ch, `"id":"f1049"`, 2*time.Second)
}

func TestTheStreamsEnd(t *testing.T) {
	set := quick()
	set.StreamLife = 300 * time.Millisecond
	s := &store{}
	v := New(s, set)
	c, url := serve(t, v, false)
	ch, _ := events(t, c, url+"/ws/logs")
	until(t, ch, "event: renew", 2*time.Second)
	if _, ok := <-ch; ok {
		t.Error("the stream went on after renew")
	}

	// A store that never answers holds up neither the keepalive nor the end.
	s.mu.Lock()
	s.hold = make(chan struct{})
	s.mu.Unlock()
	ch, _ = events(t, c, url+"/ws/logs")
	until(t, ch, ": keepalive", 2*time.Second)
	until(t, ch, "event: renew", 2*time.Second)

	// A client that left is let go, and so is the store.
	for range 3 * set.MaxStreams {
		ch, leave := events(t, c, url+"/ws/logs")
		until(t, ch, ": open", 2*time.Second)
		leave()
	}
	for deadline := time.Now().Add(3 * time.Second); len(v.streams) > 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%d streams left", len(v.streams))
		}
	}

	// Shutdown, long before the life is over.
	v = New(&store{}, quick())
	c, url = serve(t, v, false)
	ch, _ = events(t, c, url+"/ws/logs")
	until(t, ch, ": open", 2*time.Second)
	v.Close()
	v.Close()
	select {
	case <-time.After(2 * time.Second):
		t.Error("Close did not end the stream")
	case <-drained(ch):
	}
}

// A client that asks and then reads nothing: once the buffers on the way are
// full, its stream ends and its place is free.
func TestAClientThatStopsReadingIsLetGo(t *testing.T) {
	s := &store{}
	v := New(s, quick())
	_, url := serve(t, v, false)
	conn, err := net.Dial("tcp", strings.TrimPrefix(url, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := io.WriteString(conn, "GET /ws/logs HTTP/1.1\r\nHost: x\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	big := strings.Repeat("x", 64<<10)
	flood := make([]logsource.Entry, 400)
	for i := range flood {
		flood[i] = line(fmt.Sprint(i), 0)
		flood[i].Message = big
	}
	for deadline := time.Now().Add(3 * time.Second); len(v.streams) == 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the stream never began")
		}
	}
	s.add(flood...)
	for deadline := time.Now().Add(5 * time.Second); len(v.streams) > 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("a client that reads nothing still holds its stream")
		}
	}
}

func drained(ch <-chan string) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		for range ch {
		}
		close(done)
	}()
	return done
}

func TestAtMostSoManyStreams(t *testing.T) {
	set := quick()
	set.MaxStreams = 2
	c, url := serve(t, New(&store{}, set), false)
	for range 2 {
		ch, _ := events(t, c, url+"/ws/logs")
		until(t, ch, ": open", time.Second)
	}
	resp, err := c.Get(url + "/ws/logs")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") == "" || !strings.Contains(string(b), "too many") {
		t.Errorf("%d %s", resp.StatusCode, b)
	}
}

func TestWhatIsSeenIsBounded(t *testing.T) {
	s := &store{}
	tl := tail{src: s, filter: logsource.Filter{Limit: logsource.MaxLimit}, overlap: time.Minute, seen: map[string]time.Time{}}
	now := time.Now()
	for i := range 600 {
		s.lines = []logsource.Entry{{ID: fmt.Sprint(i), Timestamp: now}}
		if res := tl.look(t.Context(), now); len(res.lines) != 1 || res.err != nil {
			t.Fatalf("look %d: %+v", i, res)
		}
		now = now.Add(time.Second)
	}
	if len(tl.seen) > 62 {
		t.Errorf("%d ids kept for an overlap of 60", len(tl.seen))
	}
}

func ask(h http.HandlerFunc, method, target string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(method, target, nil))
	return rec
}

func TestHistoryAndServices(t *testing.T) {
	s := &store{}
	s.add(line("a", time.Minute), line("b", 0))
	v := New(s, quick())
	rec := ask(v.History, "GET", "/api/v1/logs?service=wotan&limit=500")
	var got []logsource.Entry
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != 200 || len(got) != 2 || got[0].ID != "a" || s.last.Limit != 500 {
		t.Fatalf("%d %s %v", rec.Code, rec.Body, err)
	}
	if rec := ask(v.Services, "GET", "/api/v1/logs/services"); rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != `["unheaded-wotan"]` {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	if rec := ask(v.History, "GET", "/api/v1/logs?level=loud"); rec.Code != 400 || !strings.Contains(rec.Body.String(), "one of trace") {
		t.Errorf("a refused filter: %d %s", rec.Code, rec.Body)
	}
	if rec := ask(v.Stream, "GET", "/ws/logs?level=loud"); rec.Code != 400 {
		t.Errorf("a refused filter on the stream: %d", rec.Code)
	}
	s.fail(fmt.Errorf("%w: status 500, code 241", logsource.ErrUnavailable))
	for name, h := range map[string]http.HandlerFunc{"history": v.History, "services": v.Services} {
		if rec := ask(h, "GET", "/x"); rec.Code != 503 || !strings.Contains(rec.Body.String(), "does not answer") || strings.Contains(rec.Body.String(), "241") {
			t.Errorf("%s of a store that does not answer: %d %s", name, rec.Code, rec.Body)
		}
		if rec := ask(h, "POST", "/x"); rec.Code != 405 {
			t.Errorf("POST %s: %d", name, rec.Code)
		}
	}
	none := New(nil, quick())
	for name, h := range map[string]http.HandlerFunc{"history": none.History, "services": none.Services, "stream": none.Stream} {
		if rec := ask(h, "GET", "/x"); rec.Code != 503 || !strings.Contains(rec.Body.String(), "not configured") {
			t.Errorf("%s without a store: %d %s", name, rec.Code, rec.Body)
		}
	}
}

func TestSettingsFromEnv(t *testing.T) {
	if s, err := SettingsFromEnv(); err != nil || s != DefaultSettings() {
		t.Fatalf("%+v %v", s, err)
	}
	t.Setenv("DASHBOARD_LOG_TAIL_INTERVAL", "5s")
	t.Setenv("DASHBOARD_LOG_MAX_STREAMS", "3")
	if s, err := SettingsFromEnv(); err != nil || s.TailInterval != 5*time.Second || s.MaxStreams != 3 {
		t.Fatalf("%+v %v", s, err)
	}
	for _, kv := range [][2]string{{"DASHBOARD_LOG_TAIL_INTERVAL", "1ms"}, {"DASHBOARD_LOG_TAIL_OVERLAP", "never"}, {"DASHBOARD_LOG_KEEPALIVE", "1h"}, {"DASHBOARD_LOG_STREAM_LIFE", "24h"}, {"DASHBOARD_LOG_MAX_STREAMS", "0"}} {
		t.Run(kv[0], func(t *testing.T) {
			t.Setenv(kv[0], kv[1])
			if _, err := SettingsFromEnv(); err == nil || !strings.Contains(err.Error(), kv[0]) {
				t.Errorf("%s=%s: %v", kv[0], kv[1], err)
			}
		})
	}
	if errors.Is(errTooMany, logsource.ErrUnavailable) {
		t.Error("the two refusals must read differently")
	}
}
