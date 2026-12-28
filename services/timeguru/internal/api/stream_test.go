// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package api

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	tsync "unheaded/services/timeguru/internal/sync"
	"unheaded/services/timeguru/internal/timeline"
)

// lockedStore serves a timeline a test may change.
type lockedStore struct {
	mu   sync.Mutex
	tl   *timeline.Timeline
	gets int
}

func (s *lockedStore) GetTimeline(context.Context) (*timeline.Timeline, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gets++
	c := *s.tl
	return &c, nil
}
func (s *lockedStore) SaveTimeline(_ context.Context, tl *timeline.Timeline) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tl = tl
	return nil
}
func (s *lockedStore) UpdateMilestone(context.Context, string, int, string) error { return nil }
func (s *lockedStore) Close() error                                               { return nil }

// The server's WriteTimeout is for one answer. A stream outlives it, and ends
// when the service stops.
func TestStream_OutlivesWriteTimeoutAndEndsAtShutdown(t *testing.T) {
	poll, write := streamPoll, streamWriteTimeout
	streamPoll, streamWriteTimeout = 20*time.Millisecond, 500*time.Millisecond
	t.Cleanup(func() { streamPoll, streamWriteTimeout = poll, write })
	t.Run("HTTP/1.1", func(t *testing.T) { testStream(t, false) })
	// Over HTTP/2 a deadline that passes ends the stream by itself, even a
	// quiet one.
	t.Run("HTTP/2", func(t *testing.T) { testStream(t, true) })
}

func testStream(t *testing.T, http2 bool) {
	store := &lockedStore{tl: createMockTimeline()}
	h := NewHandler(store)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(h.HandleTimelineStream))
	const writeTimeout = 500 * time.Millisecond
	srv.Config.WriteTimeout = writeTimeout
	srv.Config.RegisterOnShutdown(h.StopStreams)
	if srv.EnableHTTP2 = http2; http2 {
		srv.StartTLS()
	} else {
		srv.Start()
	}
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	in := bufio.NewScanner(resp.Body)
	wait := func(event string) {
		t.Helper()
		for in.Scan() {
			if in.Text() == "event: "+event {
				return
			}
		}
		t.Fatalf("the stream ended without %q: %v", event, in.Err())
	}
	wait("tasks")
	time.Sleep(2 * writeTimeout)
	next := createMockTimeline()
	next.LastUpdated = time.Now()
	_ = store.SaveTimeline(ctx, next)
	wait("update")

	stopped := make(chan error, 1)
	go func() { stopped <- srv.Config.Shutdown(ctx) }()
	for in.Scan() { // to the stream's end
	}
	if err := <-stopped; err != nil {
		t.Errorf("shutdown with an open stream: %v", err)
	}
	h.StopStreams() // twice is no panic
}

// A body over the limit is refused, not cut: YAML cut at a line still parses.
func TestImport_ABodyOverTheLimitIsRefused(t *testing.T) {
	store := &lockedStore{tl: createMockTimeline()}
	h := NewHandler(store)
	head := "version: \"1\"\nphases:\n- {id: p, name: n, status: planned}\nmilestones:\n"
	item := "- {id: m, name: n, status: pending}\n"
	body := head + strings.Repeat(item, maxImportBytes/len(item)+1)
	r := httptest.NewRequest(http.MethodPost, "/api/v1/timeline/import?format=yaml", strings.NewReader(body))
	w := httptest.NewRecorder()
	h.HandleImport(w, r)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("code %d: %.200s", w.Code, w.Body)
	}
	if store.tl.Version != "1.0.0" {
		t.Error("the cut body was saved")
	}
}

// The mirrors hold what is served when they are written, whoever asked.
func TestAutoSync_WritesWhatIsServed(t *testing.T) {
	dir := t.TempDir()
	syncer, err := tsync.NewSyncer(dir)
	if err != nil {
		t.Fatal(err)
	}
	store := &lockedStore{tl: createMockTimeline()}
	h := NewHandler(store)
	h.SetSyncer(syncer)

	h.syncMu.Lock() // the first run waits for its turn while the timeline moves on
	h.AutoSync()
	time.Sleep(200 * time.Millisecond)
	store.mu.Lock()
	if store.gets != 0 {
		t.Error("the timeline was read before the turn to write it")
	}
	store.mu.Unlock()
	next := createMockTimeline()
	next.Version = "2"
	_ = store.SaveTimeline(context.Background(), next)
	h.syncMu.Unlock()

	path := filepath.Join(dir, "timeline.json")
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if b, err := os.ReadFile(path); err == nil {
			var got timeline.Timeline
			if err := json.Unmarshal(b, &got); err != nil || got.Version != "2" {
				t.Errorf("the mirror holds version %q, %v", got.Version, err)
			}
			break
		}
		if time.Now().After(end) {
			t.Fatal("no mirror written")
		}
	}
	h.syncMu.Lock() // the YAML one too, before the directory goes
	defer h.syncMu.Unlock()
}

// A change through the API, and a sync that is asked for, reach the mirrors.
func TestTheMirrorsFollowTheAPI(t *testing.T) {
	const update, imported = `{"progress":77,"status":"blocked"}`, `{"version":"9","milestones":[{"id":"x","name":"X","status":"pending"}]}`
	for name, c := range map[string]struct {
		call func(*Handler, http.ResponseWriter)
		want string
	}{
		"update": {func(h *Handler, w http.ResponseWriter) {
			h.HandleUpdateMilestone(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(update)), "milestone-1")
		}, `"progress": 77`},
		"import": {func(h *Handler, w http.ResponseWriter) {
			h.HandleImport(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(imported)))
		}, `"version": "9"`},
		"sync": {func(h *Handler, w http.ResponseWriter) {
			h.HandleSync(w, httptest.NewRequest(http.MethodPost, "/", nil))
		}, `"version": "1.0.0"`},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			syncer, err := tsync.NewSyncer(dir, tsync.FormatJSON)
			if err != nil {
				t.Fatal(err)
			}
			h := NewHandler(&mockStore{timeline: createMockTimeline()})
			h.SetSyncer(syncer)
			w := httptest.NewRecorder()
			if c.call(h, w); w.Code != http.StatusOK {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			var got []byte
			for end := time.Now().Add(30 * time.Second); len(got) == 0 && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
				got, _ = os.ReadFile(filepath.Join(dir, "timeline.json"))
			}
			if !strings.Contains(string(got), c.want) {
				t.Errorf("the mirror lacks %s: %.300s", c.want, got)
			}
		})
	}
	w := httptest.NewRecorder()
	NewHandler(&mockStore{}).HandleSync(w, httptest.NewRequest(http.MethodPost, "/", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("sync with nowhere to write: %d, want 503", w.Code)
	}
}
